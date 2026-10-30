package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"unicloud/internal/provider"
)

// Handler processes one job. Returning nil means done.
type Handler interface {
	Process(ctx context.Context, job Job) error
}

// Error classes a Handler can return besides ordinary (retryable) errors.
var (
	// ErrWaitForAccount: the user's storage account is missing or needs
	// re-authorization. The job waits without using up an attempt.
	ErrWaitForAccount = errors.New("worker: waiting for storage account")
	// ErrNoSpace: no linked account has room for the file. The job stays
	// staged and waits without using up an attempt.
	ErrNoSpace = errors.New("worker: no linked account has room")
)

// noSpaceRetryDelay is how often a job waiting for space checks again. Linking
// an account wakes waiting jobs immediately.
const noSpaceRetryDelay = 15 * time.Minute

type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent marks an error as not worth retrying.
func Permanent(err error) error { return permanentError{err} }

// IsPermanent reports whether err was marked with Permanent.
func IsPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}

// Config tunes the pool.
type Config struct {
	Concurrency  int
	PollInterval time.Duration
	MaxAttempts  int           // after this many failed attempts a job is failed (default 5)
	StaleAfter   time.Duration // reaper threshold for stuck jobs (default 10m)
	Heartbeat    time.Duration // how often a running job refreshes locked_at (default 1m)
	ReapInterval time.Duration // how often the reaper runs (default 1m)
	// Housekeeping runs alongside the reaper (optional).
	Housekeeping func(context.Context)
}

// Pool runs Concurrency workers that poll the JobSource.
type Pool struct {
	cfg  Config
	src  JobSource
	h    Handler
	log  *slog.Logger
	now  func() time.Time
	wake chan struct{}
	// jitter returns a value in [-1, 1] applied to backoff delays.
	jitter func() float64
}

func NewPool(log *slog.Logger, src JobSource, h Handler, cfg Config) *Pool {
	if cfg.Concurrency < 1 {
		cfg.Concurrency = 1
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 2 * time.Second
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 5
	}
	if cfg.StaleAfter <= 0 {
		cfg.StaleAfter = 10 * time.Minute
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = time.Minute
	}
	if cfg.ReapInterval <= 0 {
		cfg.ReapInterval = time.Minute
	}
	return &Pool{
		cfg: cfg, src: src, h: h, log: log, now: time.Now,
		wake:   make(chan struct{}, cfg.Concurrency),
		jitter: func() float64 { return rand.Float64()*2 - 1 }, //nolint:gosec // jitter, not security
	}
}

// Wake nudges idle workers to poll now (e.g. right after an upload).
func (p *Pool) Wake() {
	for range p.cfg.Concurrency {
		select {
		case p.wake <- struct{}{}:
		default:
			return
		}
	}
}

// Run blocks until ctx is cancelled and all workers have stopped.
func (p *Pool) Run(ctx context.Context) error {
	p.log.Info("worker pool started", "concurrency", p.cfg.Concurrency)
	var wg sync.WaitGroup
	for i := range p.cfg.Concurrency {
		wg.Go(func() { p.loop(ctx, i) })
	}
	wg.Go(func() { p.reaper(ctx) })
	wg.Wait()
	p.log.Info("worker pool stopped")
	return nil
}

func (p *Pool) loop(ctx context.Context, n int) {
	for ctx.Err() == nil {
		worked, err := p.ProcessNext(ctx)
		if err != nil && ctx.Err() == nil {
			p.log.Error("worker poll failed", "worker", n, "err", err)
		}
		if worked {
			continue // there may be more work; poll again immediately
		}
		t := time.NewTimer(p.cfg.PollInterval)
		select {
		case <-ctx.Done():
		case <-p.wake:
		case <-t.C:
		}
		t.Stop()
	}
}

// ProcessNext claims and runs one job. worked is false when there was none.
func (p *Pool) ProcessNext(ctx context.Context) (worked bool, err error) {
	job, ok, err := p.src.Claim(ctx)
	if err != nil || !ok {
		return false, err
	}
	log := p.log.With("media_id", job.ID, "attempt", job.Attempts+1)
	start := p.now()

	jobCtx, cancel := context.WithCancel(ctx)
	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		t := time.NewTicker(p.cfg.Heartbeat)
		defer t.Stop()
		for {
			select {
			case <-jobCtx.Done():
				return
			case <-t.C:
				if err := p.src.Heartbeat(jobCtx, job.ID); err != nil && jobCtx.Err() == nil {
					log.Warn("heartbeat failed", "err", err)
				}
			}
		}
	}()
	perr := p.h.Process(jobCtx, job)
	cancel()
	<-hbDone

	// Record the outcome even if we are shutting down.
	octx, ocancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer ocancel()
	return true, p.settle(octx, ctx, log, job, perr, p.now().Sub(start))
}

// settle records a job's outcome: the retry/backoff state machine.
func (p *Pool) settle(ctx, runCtx context.Context, log *slog.Logger, job Job, perr error, took time.Duration) error {
	var rl *provider.RateLimitError
	switch {
	case perr == nil:
		log.Info("job done", "duration_ms", took.Milliseconds())
		return p.src.Complete(ctx, job.ID)

	case runCtx.Err() != nil:
		log.Info("job interrupted by shutdown; requeued")
		return p.src.Defer(ctx, job.ID, p.now())

	case errors.Is(perr, provider.ErrNeedsReauth), errors.Is(perr, ErrWaitForAccount):
		// Not the job's fault: wait for the user to (re)connect storage.
		log.Warn("job waiting for storage account", "err", perr)
		return p.src.Defer(ctx, job.ID, p.now().Add(time.Minute))

	case errors.Is(perr, ErrNoSpace):
		log.Warn("job waiting for storage space")
		return p.src.DeferNoSpace(ctx, job.ID, p.now().Add(noSpaceRetryDelay))

	case errors.As(perr, &rl):
		log.Warn("job rate limited", "retry_after", rl.RetryAfter)
		return p.src.Defer(ctx, job.ID, p.now().Add(rl.RetryAfter))
	}

	attempts := job.Attempts + 1
	if IsPermanent(perr) || attempts >= p.cfg.MaxAttempts {
		log.Error("job failed permanently", "err", perr, "attempts", attempts)
		return p.src.Fail(ctx, job.ID, attempts, perr.Error())
	}
	delay := Backoff(attempts, p.jitter())
	log.Warn("job failed; will retry", "err", perr, "attempts", attempts, "retry_in", delay)
	return p.src.Retry(ctx, job.ID, attempts, p.now().Add(delay), perr.Error())
}

// Backoff is the delay after the given number of failed attempts:
// 30s, 1m, 2m, 4m, ... capped at 30m, with ±20% jitter (jitter in [-1, 1]).
func Backoff(attempts int, jitter float64) time.Duration {
	const (
		base = 30 * time.Second
		cap_ = 30 * time.Minute
	)
	d := time.Duration(float64(base) * math.Pow(2, float64(max(attempts, 1)-1)))
	if d > cap_ || d <= 0 {
		d = cap_
	}
	return time.Duration(float64(d) * (1 + 0.2*max(-1, min(1, jitter))))
}

func (p *Pool) reaper(ctx context.Context) {
	t := time.NewTicker(p.cfg.ReapInterval)
	defer t.Stop()
	for {
		if n, err := p.src.Reap(ctx, p.now().Add(-p.cfg.StaleAfter)); err != nil && ctx.Err() == nil {
			p.log.Error("reaper failed", "err", err)
		} else if n > 0 {
			p.log.Warn("reaped stuck jobs", "count", n)
			p.Wake()
		}
		if p.cfg.Housekeeping != nil {
			p.cfg.Housekeeping(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// String is used in logs.
func (j Job) String() string { return fmt.Sprintf("job(%s)", j.ID) }
