package worker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"unicloud/internal/auth"
	"unicloud/internal/blobstore"
	"unicloud/internal/crypto"
	"unicloud/internal/db/dbq"
	"unicloud/internal/media"
	"unicloud/internal/media/mediatest"
	"unicloud/internal/provider"
	"unicloud/internal/provider/dropbox"
	"unicloud/internal/provider/dropbox/dropboxtest"
	"unicloud/internal/testdb"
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
	fake     *dropboxtest.Fake
	accounts *provider.Accounts
	media    *media.Service
	pipeline *Pipeline
	workers  *Pool
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := testdb.New(t)
	q := dbq.New(pool)
	fake := dropboxtest.New()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	fake.BaseURL = srv.URL
	dbx := dropbox.New(dropbox.Config{AppKey: fake.AppKey, AppSecret: fake.AppSecret, APIURL: srv.URL, ContentURL: srv.URL})
	providers := provider.Registry{dropbox.Name: dbx}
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
	return &env{t: t, pool: pool, q: q, src: src, blobs: blobs, fake: fake, accounts: accounts,
		media: media.NewService(discard, q, blobs, accounts, providers), pipeline: pipe, workers: workers}
}

// user creates a user, optionally with a linked Dropbox account.
func (e *env) user(linked bool) uuid.UUID {
	e.t.Helper()
	svc, err := auth.NewService(e.q, time.Hour)
	if err != nil {
		e.t.Fatal(err)
	}
	u, _, err := svc.Register(context.Background(), uuid.NewString()[:8]+"@example.com", "password123")
	if err != nil {
		e.t.Fatal(err)
	}
	if linked {
		if _, err := e.accounts.Link(context.Background(), u.ID, dropbox.Name, provider.LinkResult{
			RefreshToken: e.fake.IssueRefreshToken(), ExternalAccountID: "dbid:x", DisplayName: "X",
		}); err != nil {
			e.t.Fatal(err)
		}
	}
	return u.ID
}

func (e *env) upload(userID uuid.UUID, name string, data []byte) media.Item {
	e.t.Helper()
	it, dup, err := e.media.Ingest(context.Background(), userID, name, bytes.NewReader(data))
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
	linked, unlinked := e.user(true), e.user(false)

	a := e.upload(linked, "a.jpg", mediatest.JPEG(t, 8, 8, 0, time.Time{}))
	b := e.upload(linked, "b.png", mediatest.PNG(t, 8, 8))
	future := e.upload(linked, "c.jpg", mediatest.JPEG(t, 9, 9, 0, time.Time{}))
	e.exec("UPDATE media SET next_attempt_at = now() + interval '1 hour' WHERE id = $1", future.ID)
	e.upload(unlinked, "d.jpg", mediatest.JPEG(t, 10, 10, 0, time.Time{})) // no account: never claimed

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
		t.Fatal("claimed a job that is scheduled later or whose user has no account")
	}

	// A needs_reauth account pauses that user's jobs.
	e.exec("UPDATE media SET next_attempt_at = now() WHERE id = $1", future.ID)
	acct, _ := e.accounts.ForUser(ctx, linked)
	if err := e.accounts.MarkNeedsReauth(ctx, acct.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := e.src.Claim(ctx); ok {
		t.Fatal("claimed a job for a needs_reauth account")
	}
}

func TestConcurrentClaimsNeverShareAJob(t *testing.T) {
	e := newEnv(t)
	u := e.user(true)
	const n = 20
	for i := range n {
		e.upload(u, "x.jpg", mediatest.JPEG(t, 8+i, 8, 0, time.Time{}))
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
	u := e.user(true)
	it := e.upload(u, "a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	e.fake.FailNext("/2/files/get_metadata", 1000) // Dropbox keeps returning 500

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

	// Manual retry resets the counter and the job succeeds once Dropbox recovers.
	e.fake.FailNext("/2/files/get_metadata", -1000)
	if _, err := e.media.Retry(ctx, u, it.ID); err != nil {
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
	u := e.user(true)
	stuck := e.upload(u, "a.jpg", mediatest.JPEG(t, 8, 8, 0, time.Time{}))
	fresh := e.upload(u, "b.jpg", mediatest.JPEG(t, 9, 9, 0, time.Time{}))
	dying := e.upload(u, "c.jpg", mediatest.JPEG(t, 10, 10, 0, time.Time{}))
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

func TestPipelineImageEndToEnd(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(true)
	taken := time.Date(2021, 6, 15, 10, 30, 0, 0, time.Local)
	data := mediatest.JPEG(t, 2000, 1000, 6, taken)
	it := e.upload(u, "IMG_0001.JPG", data)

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
	if _, err := e.blobs.Get(ctx, media.StagingKey(u, it.ID)); !errors.Is(err, blobstore.ErrNotFound) {
		t.Fatalf("staging file still exists: %v", err)
	}
	remote, ok := e.fake.File("/media/2021/06/" + it.ID.String() + ".jpg")
	if !ok || !bytes.Equal(remote, data) || m.ProviderFileID == nil {
		t.Fatal("original not stored in Dropbox at /media/2021/06/<id>.jpg")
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
	if err := e.pipeline.Process(ctx, Job{ID: it.ID, UserID: u}); err != nil {
		t.Fatal(err)
	}
	if n := e.fake.Calls("/2/files/upload"); n != 1 {
		t.Fatalf("files/upload called %d times, want 1", n)
	}
}

func TestPipelineIsIdempotentAfterCrashMidway(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(true)
	data := mediatest.JPEG(t, 300, 200, 0, time.Time{})
	it := e.upload(u, "a.jpg", data)

	// Simulate a worker that uploaded to Dropbox but crashed before
	// recording the remote id: the file exists remotely, the row knows nothing.
	m := e.get(it.ID)
	acct, _ := e.accounts.ForUser(ctx, u)
	sp := provider.Registry{dropbox.Name: dropbox.New(dropbox.Config{AppKey: e.fake.AppKey, AppSecret: e.fake.AppSecret, APIURL: e.fake.BaseURL, ContentURL: e.fake.BaseURL})}[dropbox.Name]
	if _, err := sp.Upload(ctx, acct.Account, RemotePath(m), bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if _, err := e.workers.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	if m := e.get(it.ID); m.Status != media.StatusReady {
		t.Fatalf("status %s", m.Status)
	}
	if n := e.fake.Calls("/2/files/upload"); n != 1 {
		t.Fatalf("re-uploaded an existing file: %d uploads", n)
	}
	if e.fake.FileCount() != 1 {
		t.Fatalf("%d remote files, want 1", e.fake.FileCount())
	}
}

func TestPipelineVideo(t *testing.T) {
	e := newEnv(t)
	u := e.user(true)
	it := e.upload(u, "clip.mp4", mediatest.Video(t, 320, 240, 2))
	if _, err := e.workers.ProcessNext(context.Background()); err != nil {
		t.Fatal(err)
	}
	m := e.get(it.ID)
	if m.Status != media.StatusReady || m.DurationMs == nil || *m.Width != 320 {
		t.Fatalf("video: %s dur=%v err=%v", m.Status, m.DurationMs, m.LastError)
	}
	if _, ok := e.fake.File("/media/2020/02/" + it.ID.String() + ".mp4"); !ok {
		t.Fatal("video not uploaded under its creation date")
	}
	derivs, _ := e.q.ListDerivatives(context.Background(), it.ID)
	if len(derivs) != 2 {
		t.Fatalf("%d derivatives, want 2", len(derivs))
	}
}

func TestPipelineNeedsReauthPausesWithoutCountingAttempt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(true)
	it := e.upload(u, "a.jpg", mediatest.JPEG(t, 32, 32, 0, time.Time{}))
	e.fake.RevokeAll()

	if _, err := e.workers.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	m := e.get(it.ID)
	if m.Status != media.StatusPending || m.Attempts != 0 {
		t.Fatalf("status %s attempts %d, want pending/0", m.Status, m.Attempts)
	}
	acct, _ := e.accounts.ForUser(ctx, u)
	if acct.Status != provider.StatusNeedsReauth {
		t.Fatalf("account status %s, want needs_reauth", acct.Status)
	}
	e.exec("UPDATE media SET next_attempt_at = now() WHERE id = $1", it.ID)
	if _, ok, _ := e.src.Claim(ctx); ok {
		t.Fatal("job claimed while account needs reauth")
	}

	// Reconnecting resumes processing.
	if _, err := e.accounts.Link(ctx, u, dropbox.Name, provider.LinkResult{RefreshToken: e.fake.IssueRefreshToken(), ExternalAccountID: "dbid:x", DisplayName: "X"}); err != nil {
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
	u := e.user(true)
	data := mediatest.JPEG(t, 40, 40, 0, time.Time{})
	first := e.upload(u, "a.jpg", data)

	// At upload time: same content returns the existing item.
	it, dup, err := e.media.Ingest(ctx, u, "copy.jpg", bytes.NewReader(data))
	if err != nil || !dup || it.ID != first.ID {
		t.Fatalf("ingest duplicate: id=%v dup=%v err=%v", it.ID, dup, err)
	}
	// A different user may upload the same file.
	if _, dup, err := e.media.Ingest(ctx, e.user(true), "a.jpg", bytes.NewReader(data)); err != nil || dup {
		t.Fatalf("other user: dup=%v err=%v", dup, err)
	}

	// Safety net in the worker: a row that slipped through without a hash.
	second := e.upload(u, "b.jpg", mediatest.JPEG(t, 41, 41, 0, time.Time{}))
	staging := media.StagingKey(u, second.ID)
	if _, err := e.blobs.Put(ctx, staging, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	e.exec("UPDATE media SET sha256 = NULL, created_at = now() - interval '1 day' WHERE id = $1", second.ID)
	if err := e.pipeline.Process(ctx, Job{ID: second.ID, UserID: u}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.q.GetMedia(ctx, second.ID); err == nil {
		t.Fatal("duplicate row not removed")
	}
	if _, err := e.blobs.Get(ctx, staging); !errors.Is(err, blobstore.ErrNotFound) {
		t.Fatal("duplicate staging file not removed")
	}
}

func TestDeletedWhileQueuedIsSkipped(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.user(true)
	it := e.upload(u, "a.jpg", mediatest.JPEG(t, 8, 8, 0, time.Time{}))
	job, ok, _ := e.src.Claim(ctx)
	if !ok {
		t.Fatal("no job")
	}
	if err := e.media.Delete(ctx, u, it.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.pipeline.Process(ctx, job); err != nil {
		t.Fatal(err)
	}
	if e.fake.FileCount() != 0 {
		t.Fatal("uploaded a deleted item")
	}
}
