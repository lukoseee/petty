package worker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"petty/internal/blobstore"
	"petty/internal/crypto"
	"petty/internal/db/dbq"
	"petty/internal/media"
	"petty/internal/media/mediatest"
	"petty/internal/provider"
	"petty/internal/provider/providertest"
	"petty/internal/testdb"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// ---------------------------------------------------------------------------
// Pure state machine (no DB)

func TestBackoff(t *testing.T) {
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
	for i, w := range want {
		if got := Backoff(i+1, 0); got != w {
			t.Errorf("Backoff(%d) = %v, want %v", i+1, got, w)
		}
	}
	if got := Backoff(30, 0); got != 30*time.Minute {
		t.Errorf("cap: got %v", got)
	}
	if got := Backoff(1, 1); got != 36*time.Second {
		t.Errorf("+jitter: got %v", got)
	}
	if got := Backoff(1, -1); got != 24*time.Second {
		t.Errorf("-jitter: got %v", got)
	}
}

type call struct {
	op       string
	attempts int
	at       time.Time
	msg      string
}

// recordingSource is a JobSource that hands out one job and records outcomes.
type recordingSource struct {
	mu    sync.Mutex
	job   *Job
	calls []call
}

func (s *recordingSource) Claim(context.Context) (Job, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job == nil {
		return Job{}, false, nil
	}
	j := *s.job
	s.job = nil
	return j, true, nil
}
func (s *recordingSource) rec(c call) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, c)
	return nil
}
func (s *recordingSource) Heartbeat(context.Context, uuid.UUID) error {
	return s.rec(call{op: "heartbeat"})
}
func (s *recordingSource) Complete(context.Context, uuid.UUID) error {
	return s.rec(call{op: "complete"})
}
func (s *recordingSource) Retry(_ context.Context, _ uuid.UUID, a int, at time.Time, m string) error {
	return s.rec(call{op: "retry", attempts: a, at: at, msg: m})
}
func (s *recordingSource) Fail(_ context.Context, _ uuid.UUID, a int, m string) error {
	return s.rec(call{op: "fail", attempts: a, msg: m})
}
func (s *recordingSource) Defer(_ context.Context, _ uuid.UUID, at time.Time) error {
	return s.rec(call{op: "defer", at: at})
}
func (s *recordingSource) DeferNoSpace(_ context.Context, _ uuid.UUID, at time.Time) error {
	return s.rec(call{op: "defer_no_space", at: at})
}
func (s *recordingSource) Reap(context.Context, time.Time) (int, error) { return 0, nil }

type handlerFunc func(context.Context, Job) error

func (f handlerFunc) Process(ctx context.Context, j Job) error { return f(ctx, j) }

func TestSettleStateMachine(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		attempts int
		err      error
		want     call
	}{
		{"success", 0, nil, call{op: "complete"}},
		{"first failure retries with backoff", 0, errors.New("boom"), call{op: "retry", attempts: 1, at: now.Add(30 * time.Second), msg: "boom"}},
		{"third failure", 2, errors.New("boom"), call{op: "retry", attempts: 3, at: now.Add(2 * time.Minute), msg: "boom"}},
		{"fifth failure gives up", 4, errors.New("boom"), call{op: "fail", attempts: 5, msg: "boom"}},
		{"permanent error fails immediately", 0, Permanent(errors.New("corrupt")), call{op: "fail", attempts: 1, msg: "corrupt"}},
		{"needs reauth does not count", 3, provider.ErrNeedsReauth, call{op: "defer", at: now.Add(time.Minute)}},
		{"no account does not count", 3, ErrWaitForAccount, call{op: "defer", at: now.Add(time.Minute)}},
		{"no space does not count", 3, ErrNoSpace, call{op: "defer_no_space", at: now.Add(noSpaceRetryDelay)}},
		{"rate limit waits Retry-After", 1, &provider.RateLimitError{RetryAfter: 90 * time.Second}, call{op: "defer", at: now.Add(90 * time.Second)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := &recordingSource{job: &Job{ID: uuid.New(), Attempts: c.attempts}}
			p := NewPool(discard, src, handlerFunc(func(context.Context, Job) error { return c.err }), Config{})
			p.now = func() time.Time { return now }
			p.jitter = func() float64 { return 0 }
			worked, err := p.ProcessNext(context.Background())
			if err != nil || !worked {
				t.Fatalf("worked=%v err=%v", worked, err)
			}
			if len(src.calls) != 1 || src.calls[0] != c.want {
				t.Fatalf("calls = %+v, want [%+v]", src.calls, c.want)
			}
		})
	}
}

func TestShutdownRequeuesWithoutCountingAttempt(t *testing.T) {
	src := &recordingSource{job: &Job{ID: uuid.New(), Attempts: 2}}
	ctx, cancel := context.WithCancel(context.Background())
	p := NewPool(discard, src, handlerFunc(func(ctx context.Context, _ Job) error {
		cancel()
		<-ctx.Done()
		return ctx.Err()
	}), Config{})
	if _, err := p.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	if len(src.calls) != 1 || src.calls[0].op != "defer" {
		t.Fatalf("calls = %+v, want a single defer", src.calls)
	}
}

func TestHeartbeatWhileProcessing(t *testing.T) {
	src := &recordingSource{job: &Job{ID: uuid.New()}}
	p := NewPool(discard, src, handlerFunc(func(context.Context, Job) error {
		time.Sleep(60 * time.Millisecond)
		return nil
	}), Config{Heartbeat: 10 * time.Millisecond})
	if _, err := p.ProcessNext(context.Background()); err != nil {
		t.Fatal(err)
	}
	beats := 0
	for _, c := range src.calls {
		if c.op == "heartbeat" {
			beats++
		}
	}
	if beats < 2 {
		t.Fatalf("heartbeats = %d, want >= 2", beats)
	}
}

// ---------------------------------------------------------------------------
// Postgres-backed tests

type env struct {
	t        *testing.T
	pool     *pgxpool.Pool
	q        *dbq.Queries
	src      *PGSource
	blobs    *blobstore.Local
	storage  *providertest.Mock // the first account
	second   *providertest.Mock
	accounts *provider.Accounts
	media    *media.Service
	pipeline *Pipeline
	workers  *Pool
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := testdb.New(t)
	q := dbq.New(pool)
	storage, second := providertest.New(), providertest.New()
	providers := provider.Registry{testProvider: storage, secondProvider: second}
	box, err := crypto.NewBox(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	accounts := provider.NewAccounts(q, box)
	blobs, err := blobstore.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pipe := NewPipeline(discard, q, blobs, accounts, providers, &media.Processor{FFmpeg: "ffmpeg", FFprobe: "ffprobe"})
	src := NewPGSource(q, 5)
	workers := NewPool(discard, src, pipe, Config{})
	workers.jitter = func() float64 { return 0 }
	return &env{t: t, pool: pool, q: q, src: src, blobs: blobs, storage: storage, second: second, accounts: accounts,
		media: media.NewService(discard, q, blobs, accounts, providers), pipeline: pipe, workers: workers}
}

// The names the in-memory providers are registered as.
const (
	testProvider   = "dropbox"
	secondProvider = "second"
	testUser       = "user"
)

// link connects an account at the in-memory provider.
func (e *env) link() {
	e.t.Helper()
	if _, err := e.accounts.Link(context.Background(), testUser, testProvider, provider.LinkResult{
		RefreshToken: e.storage.IssueRefreshToken(), ExternalAccountID: "acct-1", DisplayName: "X",
	}); err != nil {
		e.t.Fatal(err)
	}
}

// linkSecond connects a second account, which comes after the first in fill order.
func (e *env) linkSecond() {
	e.t.Helper()
	if _, err := e.accounts.Link(context.Background(), testUser, secondProvider, provider.LinkResult{
		RefreshToken: e.second.IssueRefreshToken(), ExternalAccountID: "acct-2", DisplayName: "Y",
	}); err != nil {
		e.t.Fatal(err)
	}
}

// account returns the nth linked account, in fill order.
func (e *env) account(n int) provider.LinkedAccount {
	e.t.Helper()
	accounts, err := e.accounts.List(context.Background())
	if err != nil || len(accounts) <= n {
		e.t.Fatalf("accounts = %d, err=%v; want more than %d", len(accounts), err, n)
	}
	return accounts[n]
}

func (e *env) upload(name string, data []byte) media.Item {
	e.t.Helper()
	it, dup, err := e.media.Ingest(context.Background(), testUser, name, bytes.NewReader(data))
	if err != nil || dup {
		e.t.Fatalf("ingest: dup=%v err=%v", dup, err)
	}
	return it
}

func (e *env) get(id uuid.UUID) dbq.Media {
	e.t.Helper()
	m, err := e.q.GetMedia(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

func TestClaimOrderAndEligibility(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	a := e.upload("a.jpg", mediatest.JPEG(t, 8, 8, 0, time.Time{}))
	// No storage account linked yet: nothing is claimed, the job waits.
	if _, ok, _ := e.src.Claim(ctx); ok {
		t.Fatal("claimed a job with no storage account linked")
	}
	e.link()

	b := e.upload("b.png", mediatest.PNG(t, 8, 8))
	future := e.upload("c.jpg", mediatest.JPEG(t, 9, 9, 0, time.Time{}))
	e.exec("UPDATE media SET next_attempt_at = now() + interval '1 hour' WHERE id = $1", future.ID)

	j1, ok, err := e.src.Claim(ctx)
	if err != nil || !ok || j1.ID != a.ID {
		t.Fatalf("first claim = %v ok=%v err=%v, want %v", j1.ID, ok, err, a.ID)
	}
	m := e.get(a.ID)
	if m.Status != media.StatusProcessing || m.LockedAt == nil {
		t.Fatalf("claimed row: status=%s locked_at=%v", m.Status, m.LockedAt)
	}
	j2, ok, _ := e.src.Claim(ctx)
	if !ok || j2.ID != b.ID {
		t.Fatalf("second claim = %v, want %v", j2.ID, b.ID)
	}
	if _, ok, _ := e.src.Claim(ctx); ok {
		t.Fatal("claimed a job that is scheduled later")
	}

	// A needs_reauth account pauses all jobs.
	e.exec("UPDATE media SET next_attempt_at = now() WHERE id = $1", future.ID)
	acct := e.account(0)
	if err := e.accounts.MarkNeedsReauth(ctx, acct.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := e.src.Claim(ctx); ok {
		t.Fatal("claimed a job for a needs_reauth account")
	}
}

func TestAccessLostCallbackFiresOncePerFlagging(t *testing.T) {
	e := newEnv(t)
	e.link()
	ctx := context.Background()
	acct := e.account(0)
	var lost []uuid.UUID
	e.accounts.OnAccessLost(func(id uuid.UUID) { lost = append(lost, id) })
	for range 2 {
		if err := e.accounts.MarkNeedsReauth(ctx, acct.ID); err != nil {
			t.Fatal(err)
		}
	}
	if len(lost) != 1 || lost[0] != acct.ID {
		t.Fatalf("callback calls = %v; want once for %v", lost, acct.ID)
	}
}

func TestConcurrentClaimsNeverShareAJob(t *testing.T) {
	e := newEnv(t)
	e.link()
	const n = 20
	for i := range n {
		e.upload("x.jpg", mediatest.JPEG(t, 8+i, 8, 0, time.Time{}))
	}
	var mu sync.Mutex
	seen := map[uuid.UUID]int{}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				j, ok, err := e.src.Claim(context.Background())
				if err != nil {
					t.Error(err)
					return
				}
				if !ok {
					return
				}
				mu.Lock()
				seen[j.ID]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(seen) != n {
		t.Fatalf("claimed %d distinct jobs, want %d", len(seen), n)
	}
	for id, c := range seen {
		if c != 1 {
			t.Fatalf("job %s claimed %d times", id, c)
		}
	}
}

func TestRetryBackoffAndFailure(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	it := e.upload("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	e.storage.SetFailure(errors.New("provider unavailable")) // every call keeps failing

	for attempt := 1; attempt <= 5; attempt++ {
		before := time.Now()
		if worked, err := e.workers.ProcessNext(ctx); err != nil || !worked {
			t.Fatalf("attempt %d: worked=%v err=%v", attempt, worked, err)
		}
		m := e.get(it.ID)
		if int(m.Attempts) != attempt || m.LastError == nil || m.LockedAt != nil {
			t.Fatalf("attempt %d: attempts=%d last_error=%v locked_at=%v", attempt, m.Attempts, m.LastError, m.LockedAt)
		}
		if attempt < 5 {
			wantDelay := Backoff(attempt, 0)
			if m.Status != media.StatusPending {
				t.Fatalf("attempt %d: status %s, want pending", attempt, m.Status)
			}
			if d := m.NextAttemptAt.Sub(before); d < wantDelay-2*time.Second || d > wantDelay+2*time.Second {
				t.Fatalf("attempt %d: next attempt in %v, want ~%v", attempt, d, wantDelay)
			}
			// Not claimable until the backoff passes.
			if _, ok, _ := e.src.Claim(ctx); ok {
				t.Fatalf("attempt %d: job claimable during backoff", attempt)
			}
			e.exec("UPDATE media SET next_attempt_at = now() WHERE id = $1", it.ID)
		} else if m.Status != media.StatusFailed {
			t.Fatalf("after 5 attempts status = %s, want failed", m.Status)
		}
	}

	// Manual retry resets the counter and the job succeeds once the provider recovers.
	e.storage.SetFailure(nil)
	if _, err := e.media.Retry(ctx, testUser, it.ID); err != nil {
		t.Fatal(err)
	}
	if m := e.get(it.ID); m.Status != media.StatusPending || m.Attempts != 0 {
		t.Fatalf("after retry: %s attempts=%d", m.Status, m.Attempts)
	}
	if _, err := e.workers.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	if m := e.get(it.ID); m.Status != media.StatusReady {
		t.Fatalf("after recovery: %s (%v)", m.Status, m.LastError)
	}
}

func TestReaperResetsStuckJobs(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	stuck := e.upload("a.jpg", mediatest.JPEG(t, 8, 8, 0, time.Time{}))
	fresh := e.upload("b.jpg", mediatest.JPEG(t, 9, 9, 0, time.Time{}))
	dying := e.upload("c.jpg", mediatest.JPEG(t, 10, 10, 0, time.Time{}))
	e.exec("UPDATE media SET status='processing', locked_at = now() - interval '11 minutes' WHERE id = $1", stuck.ID)
	e.exec("UPDATE media SET status='processing', locked_at = now() - interval '1 minute' WHERE id = $1", fresh.ID)
	e.exec("UPDATE media SET status='processing', attempts = 4, locked_at = now() - interval '1 hour' WHERE id = $1", dying.ID)

	n, err := e.src.Reap(ctx, time.Now().Add(-10*time.Minute))
	if err != nil || n != 2 {
		t.Fatalf("reaped %d err=%v, want 2", n, err)
	}
	if m := e.get(stuck.ID); m.Status != media.StatusPending || m.LockedAt != nil || m.Attempts != 1 {
		t.Fatalf("stuck job: %s locked=%v attempts=%d", m.Status, m.LockedAt, m.Attempts)
	}
	if m := e.get(fresh.ID); m.Status != media.StatusProcessing {
		t.Fatalf("fresh job reaped: %s", m.Status)
	}
	if m := e.get(dying.ID); m.Status != media.StatusFailed || m.LastError == nil {
		t.Fatalf("job out of attempts: %s", m.Status)
	}
}

func TestExpireLoginSessions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	now := time.Now()
	insert := func(sid string, exp time.Time) {
		t.Helper()
		if err := e.q.InsertLoginSession(ctx, dbq.InsertLoginSessionParams{Sid: sid, Sub: "u", ExpiresAt: exp}); err != nil {
			t.Fatal(err)
		}
	}
	insert("live", now.Add(time.Hour))
	insert("dead", now.Add(-time.Minute))

	dead, err := e.q.LoginSessionExists(ctx, "dead")
	if err != nil || dead {
		t.Fatalf("expired session active: %v %v", dead, err)
	}
	live, err := e.q.LoginSessionExists(ctx, "live")
	if err != nil || !live {
		t.Fatalf("live session: %v %v", live, err)
	}
	e.pipeline.ExpireLoginSessions(ctx)
	var n int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM login_sessions WHERE sid = 'dead'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expired row left: n=%d err=%v", n, err)
	}
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM login_sessions WHERE sid = 'live'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("live row: n=%d err=%v", n, err)
	}
}

func TestPipelineImageEndToEnd(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	taken := time.Date(2021, 6, 15, 10, 30, 0, 0, time.Local)
	data := mediatest.JPEG(t, 2000, 1000, 6, taken)
	it := e.upload("IMG_0001.JPG", data)

	if _, err := e.workers.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	m := e.get(it.ID)
	if m.Status != media.StatusReady {
		t.Fatalf("status %s: %v", m.Status, m.LastError)
	}
	if *m.Width != 1000 || *m.Height != 2000 || !m.TakenAt.Equal(taken) {
		t.Fatalf("metadata %dx%d taken %v", *m.Width, *m.Height, m.TakenAt)
	}
	if m.StagingKey != nil {
		t.Fatal("staging key not cleared")
	}
	if _, err := e.blobs.Get(ctx, media.StagingKey(it.ID)); !errors.Is(err, blobstore.ErrNotFound) {
		t.Fatalf("staging file still exists: %v", err)
	}
	remote, ok := e.storage.File("/" + it.ID.String() + ".jpg")
	if !ok || !bytes.Equal(remote, data) || m.ProviderFileID == nil {
		t.Fatal("original not stored at the provider's root")
	}
	derivs, _ := e.q.ListDerivatives(ctx, it.ID)
	sizes := map[string][2]int32{}
	for _, d := range derivs {
		sizes[d.Kind] = [2]int32{d.Width, d.Height}
	}
	if sizes[media.Thumb400] != [2]int32{400, 800} || sizes[media.Preview1600] != [2]int32{800, 1600} {
		t.Fatalf("derivatives %v", sizes)
	}

	// Running the job again (e.g. after a crash) changes nothing and does
	// not upload a second time.
	e.exec("UPDATE media SET status='processing' WHERE id = $1", it.ID)
	if err := e.pipeline.Process(ctx, Job{ID: it.ID}); err != nil {
		t.Fatal(err)
	}
	if n := e.storage.Uploads(); n != 1 {
		t.Fatalf("uploaded %d times, want 1", n)
	}
}

func TestPipelineIsIdempotentAfterCrashMidway(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	data := mediatest.JPEG(t, 300, 200, 0, time.Time{})
	it := e.upload("a.jpg", data)

	// Simulate a worker that uploaded the original but crashed before
	// recording the remote id: the file exists remotely, the row knows nothing.
	m := e.get(it.ID)
	acct := e.account(0)
	if _, err := e.storage.Upload(ctx, acct.Account, RemotePath(m), bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if _, err := e.workers.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	if m := e.get(it.ID); m.Status != media.StatusReady {
		t.Fatalf("status %s", m.Status)
	}
	if n := e.storage.Uploads(); n != 1 {
		t.Fatalf("re-uploaded an existing file: %d uploads", n)
	}
	if e.storage.FileCount() != 1 {
		t.Fatalf("%d remote files, want 1", e.storage.FileCount())
	}
}

func TestPipelineVideo(t *testing.T) {
	e := newEnv(t)
	e.link()
	it := e.upload("clip.mp4", mediatest.Video(t, 320, 240, 2))
	if _, err := e.workers.ProcessNext(context.Background()); err != nil {
		t.Fatal(err)
	}
	m := e.get(it.ID)
	if m.Status != media.StatusReady || m.DurationMs == nil || *m.Width != 320 {
		t.Fatalf("video: %s dur=%v err=%v", m.Status, m.DurationMs, m.LastError)
	}
	if _, ok := e.storage.File("/" + it.ID.String() + ".mp4"); !ok {
		t.Fatal("video not uploaded to the provider's root")
	}
	derivs, _ := e.q.ListDerivatives(context.Background(), it.ID)
	if len(derivs) != 2 {
		t.Fatalf("%d derivatives, want 2", len(derivs))
	}
}

func TestPipelineNeedsReauthPausesWithoutCountingAttempt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	it := e.upload("a.jpg", mediatest.JPEG(t, 32, 32, 0, time.Time{}))
	e.storage.RevokeAll()

	if _, err := e.workers.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	m := e.get(it.ID)
	if m.Status != media.StatusPending || m.Attempts != 0 {
		t.Fatalf("status %s attempts %d, want pending/0", m.Status, m.Attempts)
	}
	if acct := e.account(0); acct.Status != provider.StatusNeedsReauth {
		t.Fatalf("account status %s, want needs_reauth", acct.Status)
	}
	e.exec("UPDATE media SET next_attempt_at = now() WHERE id = $1", it.ID)
	if _, ok, _ := e.src.Claim(ctx); ok {
		t.Fatal("job claimed while account needs reauth")
	}

	// Reconnecting resumes processing.
	if _, err := e.accounts.Link(ctx, testUser, testProvider, provider.LinkResult{RefreshToken: e.storage.IssueRefreshToken(), ExternalAccountID: "acct-1", DisplayName: "X"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.workers.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	if m := e.get(it.ID); m.Status != media.StatusReady {
		t.Fatalf("after reconnect: %s", m.Status)
	}
}

func TestDuplicateDetection(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	data := mediatest.JPEG(t, 40, 40, 0, time.Time{})
	first := e.upload("a.jpg", data)

	// At upload time: same content returns the existing item.
	it, dup, err := e.media.Ingest(ctx, testUser, "copy.jpg", bytes.NewReader(data))
	if err != nil || !dup || it.ID != first.ID {
		t.Fatalf("ingest duplicate: id=%v dup=%v err=%v", it.ID, dup, err)
	}
	// No second row, so no job for the worker.
	var n int
	if err := e.pool.QueryRow(ctx, "SELECT count(*) FROM media").Scan(&n); err != nil || n != 1 {
		t.Fatalf("media rows = %d, err = %v; want 1", n, err)
	}
}

func TestDeletedWhileQueuedIsSkipped(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	it := e.upload("a.jpg", mediatest.JPEG(t, 8, 8, 0, time.Time{}))
	job, ok, _ := e.src.Claim(ctx)
	if !ok {
		t.Fatal("no job")
	}
	if err := e.media.Delete(ctx, testUser, it.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.pipeline.Process(ctx, job); err != nil {
		t.Fatal(err)
	}
	if e.storage.FileCount() != 0 {
		t.Fatal("uploaded a deleted item")
	}
}

func TestUnlinkCleanupLeavesRemoteFile(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	item := e.upload("a.jpg", mediatest.JPEG(t, 8, 8, 0, time.Time{}))
	for {
		worked, err := e.workers.ProcessNext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			break
		}
	}
	m := e.get(item.ID)

	if err := e.accounts.Unlink(ctx, e.account(0).ID); err != nil {
		t.Fatal(err)
	}
	if err := e.media.ForgetAll(ctx, testUser); err != nil {
		t.Fatal(err)
	}
	if err := e.pipeline.cleanupDeleted(ctx, m, m.ProviderFileID); err != nil {
		t.Fatal(err)
	}
	if e.storage.FileCount() != 1 {
		t.Fatalf("remote files after unlink cleanup = %d, want 1", e.storage.FileCount())
	}
}

// ---------------------------------------------------------------------------
// Routing across several accounts

func (e *env) process() {
	e.t.Helper()
	if worked, err := e.workers.ProcessNext(context.Background()); err != nil || !worked {
		e.t.Fatalf("worked=%v err=%v", worked, err)
	}
}

// assertStoredIn checks the item is ready, in the given account, and nowhere else.
func (e *env) assertStoredIn(id uuid.UUID, want int) {
	e.t.Helper()
	m := e.get(id)
	if m.Status != media.StatusReady {
		e.t.Fatalf("status %s: %v", m.Status, m.LastError)
	}
	if m.ProviderAccountID == nil || *m.ProviderAccountID != e.account(want).ID {
		e.t.Fatalf("stored in %v, want account %d", m.ProviderAccountID, want)
	}
	counts := []int{e.storage.FileCount(), e.second.FileCount()}
	wantCounts := []int{0, 0}
	wantCounts[want] = 1
	if !slices.Equal(counts, wantCounts) {
		e.t.Fatalf("remote files = %v, want %v", counts, wantCounts)
	}
}

func TestRoutingUsesFirstAccountWithRoom(t *testing.T) {
	e := newEnv(t)
	e.link()
	e.linkSecond()
	it := e.upload("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	if it.ProviderAccountID == nil || *it.ProviderAccountID != e.account(0).ID {
		t.Fatalf("assigned to %v, want the first account", it.ProviderAccountID)
	}
	e.process()
	e.assertStoredIn(it.ID, 0)
}

func TestRoutingAssignsToNextAccountWhenFirstIsFull(t *testing.T) {
	e := newEnv(t)
	e.link()
	e.linkSecond()
	e.storage.SetCapacity(10)
	it := e.upload("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	if it.ProviderAccountID == nil || *it.ProviderAccountID != e.account(1).ID {
		t.Fatalf("assigned to %v, want the second account", it.ProviderAccountID)
	}
	e.process()
	e.assertStoredIn(it.ID, 1)
}

func TestRoutingMovesOnWhenAccountFillsAfterAdmission(t *testing.T) {
	e := newEnv(t)
	e.link()
	e.linkSecond()
	it := e.upload("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	e.storage.SetCapacity(10) // assigned to the first, which then fills up
	e.process()
	e.assertStoredIn(it.ID, 1)
}

func TestRoutingMovesOnWhenUploadReportsInsufficientSpace(t *testing.T) {
	e := newEnv(t)
	e.link()
	e.linkSecond()
	e.storage.SetCapacity(10)
	e.storage.HideQuota() // no limit reported, so only the upload can tell
	it := e.upload("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	if it.ProviderAccountID == nil || *it.ProviderAccountID != e.account(0).ID {
		t.Fatalf("assigned to %v, want the first account (unknown quota fits)", it.ProviderAccountID)
	}
	e.process()
	e.assertStoredIn(it.ID, 1)
}

func TestRoutingSkipsAccountThatLostAccess(t *testing.T) {
	e := newEnv(t)
	e.link()
	e.linkSecond()
	it := e.upload("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	e.storage.RevokeAll()
	e.process()
	e.assertStoredIn(it.ID, 1)
	if s := e.account(0).Status; s != provider.StatusNeedsReauth {
		t.Fatalf("first account status %s, want needs_reauth", s)
	}
}

func TestRoutingAllFullWaitsWithoutUsingAttempts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	e.linkSecond()
	it := e.upload("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	e.storage.SetCapacity(10)
	e.second.SetCapacity(10)
	before := time.Now()
	e.process()

	m := e.get(it.ID)
	if m.Status != media.StatusPending || m.Attempts != 0 || !m.WaitingForSpace || m.StagingKey == nil {
		t.Fatalf("status=%s attempts=%d waiting=%v staging=%v", m.Status, m.Attempts, m.WaitingForSpace, m.StagingKey)
	}
	if d := m.NextAttemptAt.Sub(before); d < noSpaceRetryDelay-time.Minute || d > noSpaceRetryDelay+time.Minute {
		t.Fatalf("next attempt in %v, want ~%v", d, noSpaceRetryDelay)
	}
	if _, ok, _ := e.src.Claim(ctx); ok {
		t.Fatal("job claimable while waiting")
	}

	// Linking wakes waiting jobs immediately, and the new account takes the file.
	e.second.SetCapacity(1 << 30)
	e.linkSecond()
	e.process()
	m = e.get(it.ID)
	if m.Status != media.StatusReady || m.WaitingForSpace {
		t.Fatalf("after linking: status=%s waiting=%v", m.Status, m.WaitingForSpace)
	}
}

func TestRetryResumesItemWaitingForSpace(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	it := e.upload("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	e.storage.SetCapacity(10)
	e.process()
	if !e.get(it.ID).WaitingForSpace {
		t.Fatal("not waiting for space")
	}
	e.storage.SetCapacity(1 << 30)
	if _, err := e.media.Retry(ctx, testUser, it.ID); err != nil {
		t.Fatal(err)
	}
	e.process()
	e.assertStoredIn(it.ID, 0)
}

func TestRoutingOutageDoesNotSpillToNextAccount(t *testing.T) {
	e := newEnv(t)
	e.link()
	e.linkSecond()
	it := e.upload("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	e.storage.SetFailure(errors.New("provider unavailable"))
	e.process()
	m := e.get(it.ID)
	if m.Status != media.StatusPending || m.Attempts != 1 || m.WaitingForSpace {
		t.Fatalf("status=%s attempts=%d waiting=%v", m.Status, m.Attempts, m.WaitingForSpace)
	}
	if e.second.FileCount() != 0 {
		t.Fatal("file spilled to the second account during an outage")
	}
}

func TestRoutingTriesAssignedAccountFirst(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	e.linkSecond()
	data := mediatest.JPEG(t, 16, 16, 0, time.Time{})
	it := e.upload("a.jpg", data)

	// A crash after uploading to the second account, before recording the id.
	second := e.account(1)
	e.exec("UPDATE media SET provider_account_id = $2 WHERE id = $1", it.ID, second.ID)
	if _, err := e.second.Upload(ctx, second.Account, RemotePath(e.get(it.ID)), bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	e.process()
	e.assertStoredIn(it.ID, 1)
	if n := e.second.Uploads(); n != 1 {
		t.Fatalf("%d uploads to the second account, want 1", n)
	}
}

func TestAdmissionCountsQueuedFilesAndRejectsWhenFull(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	a := mediatest.JPEG(t, 16, 16, 0, time.Time{})
	b := mediatest.JPEG(t, 17, 16, 0, time.Time{})
	// Room for a or b, not both, and nothing has been uploaded yet.
	e.storage.SetCapacity(int64(max(len(a), len(b))))

	first := e.upload("a.jpg", a)
	_, _, err := e.media.Ingest(ctx, testUser, "b.jpg", bytes.NewReader(b))
	if !errors.Is(err, media.ErrStorageFull) {
		t.Fatalf("second file: err=%v, want ErrStorageFull", err)
	}
	var staged int
	if err := e.pool.QueryRow(ctx, "SELECT count(*) FROM media").Scan(&staged); err != nil || staged != 1 {
		t.Fatalf("media rows = %d, err=%v; want 1", staged, err)
	}

	// A duplicate needs no space, so it is still accepted.
	dup, isDup, err := e.media.Ingest(ctx, testUser, "again.jpg", bytes.NewReader(a))
	if err != nil || !isDup || dup.ID != first.ID {
		t.Fatalf("duplicate: dup=%v err=%v", isDup, err)
	}

	// Another account takes the rejected file.
	e.linkSecond()
	second := e.upload("b.jpg", b)
	if *second.ProviderAccountID != e.account(1).ID {
		t.Fatalf("assigned to %v, want the second account", second.ProviderAccountID)
	}
}

func TestFitsRequiresOneAccountToHoldTheWholeFile(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	e.linkSecond()
	e.storage.SetCapacity(100)
	e.second.SetCapacity(100)
	// 150 fits only across both, so it is refused; the rest fill the accounts.
	fits, err := e.media.Fits(ctx, testUser, []int64{150, 60, 60, 60, 60})
	if err != nil {
		t.Fatal(err)
	}
	if want := []bool{false, true, true, false, false}; !slices.Equal(fits, want) {
		t.Fatalf("fits = %v, want %v", fits, want)
	}
}

func TestIngestWithNoActiveAccountStaysUnassigned(t *testing.T) {
	e := newEnv(t)
	e.link()
	if err := e.accounts.MarkNeedsReauth(context.Background(), e.account(0).ID); err != nil {
		t.Fatal(err)
	}
	it := e.upload("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	if it.ProviderAccountID != nil {
		t.Fatalf("assigned to %v, want none", it.ProviderAccountID)
	}
}

func TestLinkingSameAccountKeepsItsID(t *testing.T) {
	e := newEnv(t)
	e.link()
	id := e.account(0).ID
	e.link()
	accounts, err := e.accounts.List(context.Background())
	if err != nil || len(accounts) != 1 || accounts[0].ID != id {
		t.Fatalf("accounts = %+v, err=%v; want the same single account", accounts, err)
	}
}

func TestSaveRefreshTokenReplacesStoredToken(t *testing.T) {
	e := newEnv(t)
	e.link()
	acct := e.account(0)
	if err := e.accounts.SaveRefreshToken(context.Background(), acct.ID, "rotated"); err != nil {
		t.Fatal(err)
	}
	if got := e.account(0); got.RefreshToken != "rotated" || got.ID != acct.ID {
		t.Fatalf("token = %q, id = %v; want the rotated token on the same account", got.RefreshToken, got.ID)
	}
}

// ---------------------------------------------------------------------------
// Importing changes made directly in storage

func (e *env) mediaCount() int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), "SELECT count(*) FROM media").Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) applyChanges(changes ...provider.Change) {
	e.t.Helper()
	if err := e.media.Importer(nil).Apply(context.Background(), e.account(0), changes); err != nil {
		e.t.Fatal(err)
	}
}

func added(path, id string, data []byte) provider.Change {
	return provider.Change{Path: path, RemoteID: id, Size: int64(len(data))}
}

func TestImportFileAddedInStorage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	data := mediatest.JPEG(t, 300, 200, 0, time.Time{})
	id := e.storage.Put("/holiday.jpg", data)

	e.applyChanges(added("/holiday.jpg", id, data))
	var row dbq.Media
	if err := e.pool.QueryRow(ctx, "SELECT id FROM media").Scan(&row.ID); err != nil {
		t.Fatal(err)
	}
	m := e.get(row.ID)
	if m.Status != media.StatusPending || m.ProviderFileID == nil || *m.ProviderFileID != id ||
		m.ProviderPath == nil || *m.ProviderPath != "/holiday.jpg" || m.OriginalFilename != "holiday.jpg" {
		t.Fatalf("imported row: status=%s file=%v path=%v name=%q", m.Status, m.ProviderFileID, m.ProviderPath, m.OriginalFilename)
	}

	// The worker renders thumbnails but does not upload it again.
	e.process()
	m = e.get(row.ID)
	if m.Status != media.StatusReady || m.StagingKey != nil || e.storage.Uploads() != 0 {
		t.Fatalf("after processing: status=%s staging=%v uploads=%d", m.Status, m.StagingKey, e.storage.Uploads())
	}
	if derivs, _ := e.q.ListDerivatives(ctx, row.ID); len(derivs) != 2 {
		t.Fatalf("%d derivatives, want 2", len(derivs))
	}

	// The same change again (a re-fetched page) changes nothing.
	e.applyChanges(added("/holiday.jpg", id, data))
	if n := e.mediaCount(); n != 1 {
		t.Fatalf("%d media rows after re-applying, want 1", n)
	}
}

func TestImportSkipsOwnUploadsDuplicatesAndOtherFiles(t *testing.T) {
	e := newEnv(t)
	e.link()
	data := mediatest.JPEG(t, 40, 30, 0, time.Time{})

	// Our own upload, stored but its id not recorded yet.
	it := e.upload("a.jpg", data)
	remote := RemotePath(e.get(it.ID))
	ownID := e.storage.Put(remote, data)
	// The same content under another name, and a file that is not media.
	dupID := e.storage.Put("/copy.jpg", data)
	txtID := e.storage.Put("/notes.txt", []byte("hello"))

	e.applyChanges(added(remote, ownID, data), added("/copy.jpg", dupID, data), added("/notes.txt", txtID, []byte("hello")))
	if n := e.mediaCount(); n != 1 {
		t.Fatalf("%d media rows, want only the original upload", n)
	}

	// Once our upload is done its file id is known, so it is skipped by id.
	e.process()
	e.applyChanges(added(remote, *e.get(it.ID).ProviderFileID, data))
	if n := e.mediaCount(); n != 1 {
		t.Fatalf("%d media rows after upload, want 1", n)
	}
}

func TestImportDeletionForgetsItems(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()

	// An upload of ours, deleted in storage by its path.
	it := e.upload("a.jpg", mediatest.JPEG(t, 40, 30, 0, time.Time{}))
	e.process()
	path := *e.get(it.ID).ProviderPath
	e.applyChanges(provider.Change{Path: strings.ToUpper(path), Deleted: true}) // case-insensitive
	if _, err := e.q.GetMedia(ctx, it.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("item still in the library after its file was deleted: %v", err)
	}
	if e.storage.FileCount() != 1 {
		t.Fatal("forgetting an item deleted a remote file")
	}

	// Files in a folder go when the folder is deleted.
	data := mediatest.JPEG(t, 41, 30, 0, time.Time{})
	id := e.storage.Put("/Trip/b.jpg", data)
	e.applyChanges(added("/Trip/b.jpg", id, data))
	e.process()
	e.applyChanges(provider.Change{Path: "/Trip", Deleted: true})
	if n := e.mediaCount(); n != 0 {
		t.Fatalf("%d media rows after deleting the folder, want 0", n)
	}
}

func TestImportReplacedFileIsReimported(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	before := mediatest.JPEG(t, 40, 30, 0, time.Time{})
	id := e.storage.Put("/x.jpg", before)
	e.applyChanges(added("/x.jpg", id, before))
	e.process()

	after := mediatest.JPEG(t, 80, 60, 0, time.Time{})
	if e.storage.Put("/x.jpg", after) != id {
		t.Fatal("overwrite changed the file id")
	}
	e.applyChanges(added("/x.jpg", id, after))
	e.process()

	var size int64
	if err := e.pool.QueryRow(ctx, "SELECT size_bytes FROM media WHERE status = 'ready'").Scan(&size); err != nil {
		t.Fatal(err)
	}
	if n := e.mediaCount(); n != 1 || size != int64(len(after)) {
		t.Fatalf("rows=%d size=%d; want one item with the new content (%d bytes)", n, size, len(after))
	}
}

func TestImportDeletionByRemoteID(t *testing.T) {
	e := newEnv(t)
	e.link()
	data := mediatest.JPEG(t, 40, 30, 0, time.Time{})
	id := e.storage.Put("/a.jpg", data)
	e.applyChanges(added("/a.jpg", id, data))
	e.process()

	// OneDrive reports deletions by id only (no path).
	e.applyChanges(provider.Change{RemoteID: "unknown", Deleted: true}, provider.Change{RemoteID: id, Deleted: true})
	if n := e.mediaCount(); n != 0 {
		t.Fatalf("%d media rows after deleting by id, want 0", n)
	}
}

func TestForgetAccountFiles(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	e.linkSecond()

	// Two stored in the first account, one in the second, one queued.
	a := e.upload("a.jpg", mediatest.JPEG(t, 40, 30, 0, time.Time{}))
	b := e.upload("b.jpg", mediatest.JPEG(t, 41, 30, 0, time.Time{}))
	e.process()
	e.process()
	e.storage.SetCapacity(e.storage.Used())
	other := e.upload("c.jpg", mediatest.JPEG(t, 42, 30, 0, time.Time{}))
	e.process()
	e.storage.SetCapacity(1 << 30)
	queued := e.upload("d.jpg", mediatest.JPEG(t, 43, 30, 0, time.Time{}))

	if err := e.media.Importer(nil).ForgetAccountFiles(ctx, e.account(0)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{a.ID, b.ID} {
		if _, err := e.q.GetMedia(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("item %s of the deleted folder still in the library: %v", id, err)
		}
	}
	if e.get(other.ID).Status != media.StatusReady {
		t.Fatal("the other account's item was removed")
	}
	if q := e.get(queued.ID); q.ProviderFileID != nil || q.StagingKey == nil {
		t.Fatalf("queued upload changed: %+v", q)
	}
}

func TestTrashedFolderHidesFilesAndSkipsUploads(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	e.linkSecond()
	stored := e.upload("a.jpg", mediatest.JPEG(t, 40, 30, 0, time.Time{}))
	e.process()
	first := e.account(0)

	if err := e.accounts.SetFolderTrashed(ctx, first.ID, true); err != nil {
		t.Fatal(err)
	}
	page, err := e.media.List(ctx, testUser, "", 100, "")
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("library while trashed: %d items, err=%v; want hidden", len(page.Items), err)
	}
	// New uploads go to the other account.
	next := e.upload("b.jpg", mediatest.JPEG(t, 41, 30, 0, time.Time{}))
	if *next.ProviderAccountID != e.account(1).ID {
		t.Fatalf("assigned to %v, want the second account", next.ProviderAccountID)
	}

	// Restored: shown again, as before.
	if err := e.accounts.SetFolderTrashed(ctx, first.ID, false); err != nil {
		t.Fatal(err)
	}
	page, _ = e.media.List(ctx, testUser, "", 100, "")
	ids := map[uuid.UUID]bool{}
	for _, it := range page.Items {
		ids[it.ID] = true
	}
	if !ids[stored.ID] || !ids[next.ID] {
		t.Fatalf("library after restore: %v", ids)
	}
}

// laggingQuota reports nothing used yet, as Box does for a while after uploads.
type laggingQuota struct{ provider.StorageProvider }

func (laggingQuota) Quota(context.Context, provider.Account) (int64, int64, error) {
	return 0, 1 << 30, nil
}

func TestQuotaCountsStoredBytesWhileProviderLags(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	stored := e.upload("a.jpg", mediatest.JPEG(t, 40, 30, 0, time.Time{}))
	e.process()
	acct := e.account(0)
	size := e.get(stored.ID).SizeBytes

	usage, err := e.accounts.Quota(ctx, laggingQuota{e.storage}, acct.Account)
	if err != nil || usage.Used != size || usage.Total != 1<<30 || usage.Library != size {
		t.Fatalf("quota = %+v, %v; want the stored original counted as used and as library", usage, err)
	}
	// Once the provider's own figure is higher (other files too), it wins;
	// the library part stays what Petty stored.
	usage, err = e.accounts.Quota(ctx, e.storage, acct.Account)
	if err != nil || usage.Used != e.storage.Used() || usage.Library != size {
		t.Fatalf("quota = %+v, %v; want the provider's %d used", usage, err, e.storage.Used())
	}
}

func TestListFiltersByProvider(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.link()
	e.linkSecond()
	first := e.upload("a.jpg", mediatest.JPEG(t, 40, 30, 0, time.Time{}))
	// Route the next upload to the second account.
	if err := e.accounts.SetFolderTrashed(ctx, e.account(0).ID, true); err != nil {
		t.Fatal(err)
	}
	second := e.upload("b.jpg", mediatest.JPEG(t, 41, 30, 0, time.Time{}))
	if err := e.accounts.SetFolderTrashed(ctx, e.account(0).ID, false); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]uuid.UUID{
		"":             {second.ID, first.ID},
		testProvider:   {first.ID},
		secondProvider: {second.ID},
		"onedrive":     nil,
	} {
		page, err := e.media.List(ctx, testUser, "", 100, name)
		if err != nil {
			t.Fatal(err)
		}
		var got []uuid.UUID
		for _, it := range page.Items {
			got = append(got, it.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("provider %q: %v, want %v", name, got, want)
		}
	}
}
