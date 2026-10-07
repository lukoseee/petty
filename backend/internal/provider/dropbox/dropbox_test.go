package dropbox_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"unicloud/internal/provider"
	"unicloud/internal/provider/dropbox"
	"unicloud/internal/provider/dropbox/dropboxtest"
)

func setup(t *testing.T, tweak func(*dropbox.Config)) (*dropbox.Client, *dropboxtest.Fake, provider.Account) {
	t.Helper()
	fake := dropboxtest.New()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	fake.BaseURL = srv.URL
	cfg := dropbox.Config{
		AppKey:       fake.AppKey,
		AppSecret:    fake.AppSecret,
		RedirectURI:  "http://app.test/callback",
		AuthorizeURL: srv.URL + "/oauth2/authorize",
		APIURL:       srv.URL,
		ContentURL:   srv.URL,
	}
	if tweak != nil {
		tweak(&cfg)
	}
	return dropbox.New(cfg), fake, provider.Account{RefreshToken: fake.IssueRefreshToken()}
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestOAuthAuthorizeAndExchangeWithPKCE(t *testing.T) {
	c, fake, _ := setup(t, nil)
	ctx := context.Background()

	verifier := base64.RawURLEncoding.EncodeToString(randomBytes(t, 32))
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	authURL := c.AuthorizeURL("the-state", challenge)
	u, _ := url.Parse(authURL)
	q := u.Query()
	for k, want := range map[string]string{
		"client_id": fake.AppKey, "response_type": "code", "token_access_type": "offline",
		"code_challenge_method": "S256", "code_challenge": challenge, "state": "the-state",
		"redirect_uri": "http://app.test/callback",
	} {
		if got := q.Get(k); got != want {
			t.Errorf("authorize param %s = %q, want %q", k, got, want)
		}
	}

	// "User approves": the fake redirects to redirect_uri with a code.
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc.Query().Get("state") != "the-state" {
		t.Fatalf("state not echoed: %s", loc)
	}
	code := loc.Query().Get("code")

	// Wrong verifier is rejected.
	if _, err := c.Exchange(ctx, code, "wrong-verifier-wrong-verifier-wrong-verifier"); err == nil {
		t.Fatal("exchange with wrong verifier succeeded")
	}

	// The code was consumed above, so get a fresh one.
	resp, _ = noRedirect.Get(authURL)
	_ = resp.Body.Close()
	loc, _ = url.Parse(resp.Header.Get("Location"))
	res, err := c.Exchange(ctx, loc.Query().Get("code"), verifier)
	if err != nil {
		t.Fatal(err)
	}
	if res.RefreshToken == "" || res.ExternalAccountID != fake.AccountID || !strings.Contains(res.DisplayName, fake.DisplayName) {
		t.Fatalf("unexpected link result: %+v", res)
	}

	// The access token from the exchange is cached: no refresh needed.
	if _, _, err := c.Quota(ctx, provider.Account{RefreshToken: res.RefreshToken}); err != nil {
		t.Fatal(err)
	}
	if n := fake.Calls("/oauth2/token"); n != 2 { // 1 failed + 1 successful exchange
		t.Fatalf("token endpoint calls = %d, want 2", n)
	}
}

func TestUploadSmallFileAndIdempotency(t *testing.T) {
	c, fake, acct := setup(t, nil)
	ctx := context.Background()
	data := randomBytes(t, 4096)

	id, err := c.Upload(ctx, acct, "/media/2026/10/abc.jpg", bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(id, "id:") {
		t.Fatalf("unexpected id %q", id)
	}
	got, ok := fake.File("/media/2026/10/abc.jpg")
	if !ok || !bytes.Equal(got, data) {
		t.Fatal("stored content mismatch")
	}

	// Second upload of the same path+size finds the existing file and does
	// not send the bytes again (the reader is never read).
	id2, err := c.Upload(ctx, acct, "/media/2026/10/abc.jpg", failingReader{}, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if id2 != id {
		t.Fatalf("idempotent upload returned %q, want %q", id2, id)
	}
	if n := fake.Calls("/2/files/upload"); n != 1 {
		t.Fatalf("files/upload calls = %d, want 1", n)
	}
	// Token was fetched once and cached across calls.
	if n := fake.Calls("/oauth2/token"); n != 1 {
		t.Fatalf("token refreshes = %d, want 1", n)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("must not be read") }

func TestUploadLargeFileUsesChunkedSession(t *testing.T) {
	for _, size := range []int{1000, 1200, 1001} { // exact multiple, partial last chunk
		c, fake, acct := setup(t, func(cfg *dropbox.Config) {
			cfg.SingleUploadLimit = 500
			cfg.ChunkSize = 200
		})
		data := randomBytes(t, size)
		id, err := c.Upload(context.Background(), acct, "/media/big.mp4", io.NopCloser(bytes.NewReader(data)), int64(size))
		if err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		got, _ := fake.File("/media/big.mp4")
		if !bytes.Equal(got, data) || id == "" {
			t.Fatalf("size %d: content mismatch (%d bytes stored)", size, len(got))
		}
		if fake.Calls("/2/files/upload") != 0 || fake.Calls("/2/files/upload_session/start") != 1 || fake.Calls("/2/files/upload_session/finish") != 1 {
			t.Fatalf("size %d: wrong endpoints used", size)
		}
		wantAppends := (size+199)/200 - 1
		if n := fake.Calls("/2/files/upload_session/append_v2"); n != wantAppends {
			t.Fatalf("size %d: appends = %d, want %d", size, n, wantAppends)
		}
	}
}

func TestUploadShortReaderFails(t *testing.T) {
	c, _, acct := setup(t, func(cfg *dropbox.Config) { cfg.SingleUploadLimit = 10; cfg.ChunkSize = 8 })
	_, err := c.Upload(context.Background(), acct, "/x", bytes.NewReader([]byte("short")), 100)
	if err == nil {
		t.Fatal("expected error for reader shorter than size")
	}
}

func TestExpiredAccessTokenIsRefreshed(t *testing.T) {
	c, fake, acct := setup(t, nil)
	ctx := context.Background()
	if _, _, err := c.Quota(ctx, acct); err != nil {
		t.Fatal(err)
	}
	fake.ExpireAccessTokens()
	if _, _, err := c.Quota(ctx, acct); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
	if n := fake.Calls("/oauth2/token"); n != 2 {
		t.Fatalf("token calls = %d, want 2 (initial + refresh after 401)", n)
	}
}

func TestRevokedRefreshTokenReturnsErrNeedsReauth(t *testing.T) {
	c, fake, acct := setup(t, nil)
	ctx := context.Background()
	fake.RevokeAll()
	_, err := c.Upload(ctx, acct, "/a.jpg", bytes.NewReader([]byte("x")), 1)
	if !errors.Is(err, provider.ErrNeedsReauth) {
		t.Fatalf("got %v, want ErrNeedsReauth", err)
	}
	if _, _, err := c.TemporaryURL(ctx, acct, "id:x"); !errors.Is(err, provider.ErrNeedsReauth) {
		t.Fatalf("got %v, want ErrNeedsReauth", err)
	}
	if _, _, err := c.Quota(ctx, provider.Account{}); !errors.Is(err, provider.ErrNeedsReauth) {
		t.Fatalf("empty refresh token: got %v", err)
	}
}

func TestRateLimitShortWaitIsRetriedInline(t *testing.T) {
	c, fake, acct := setup(t, nil)
	fake.RateLimit("/2/users/get_space_usage", 0)
	fake.RateLimit("/2/users/get_space_usage", 0)
	if _, _, err := c.Quota(context.Background(), acct); err != nil {
		t.Fatalf("expected inline retry to succeed: %v", err)
	}
	if n := fake.Calls("/2/users/get_space_usage"); n != 3 {
		t.Fatalf("calls = %d, want 3", n)
	}
}

func TestRateLimitLongWaitIsReturned(t *testing.T) {
	c, fake, acct := setup(t, nil)
	fake.RateLimit("/2/files/get_temporary_link", 120)
	start := time.Now()
	_, _, err := c.TemporaryURL(context.Background(), acct, "id:x")
	var rl *provider.RateLimitError
	if !errors.As(err, &rl) || rl.RetryAfter != 120*time.Second {
		t.Fatalf("got %v, want RateLimitError(120s)", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("should not have slept on a long Retry-After")
	}
}

func TestRateLimitedUploadRewindsSeekableBody(t *testing.T) {
	c, fake, acct := setup(t, nil)
	data := randomBytes(t, 2048)
	fake.RateLimit("/2/files/upload", 0)
	if _, err := c.Upload(context.Background(), acct, "/r.jpg", bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	got, _ := fake.File("/r.jpg")
	if !bytes.Equal(got, data) {
		t.Fatal("retried upload content mismatch")
	}
}

func TestServerErrorsAreRetried(t *testing.T) {
	c, fake, acct := setup(t, nil)
	fake.FailNext("/2/users/get_space_usage", 2)
	if _, _, err := c.Quota(context.Background(), acct); err != nil {
		t.Fatalf("expected retries to succeed: %v", err)
	}
	fake.FailNext("/2/users/get_space_usage", 5)
	_, _, err := c.Quota(context.Background(), acct)
	var apiErr *dropbox.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 500 || !apiErr.Retryable() {
		t.Fatalf("got %v, want retryable APIError 500", err)
	}
}

func TestTemporaryURLDeleteAndQuota(t *testing.T) {
	c, _, acct := setup(t, nil)
	ctx := context.Background()
	data := randomBytes(t, 1000)
	id, err := c.Upload(ctx, acct, "/media/v.mp4", bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}

	link, exp, err := c.TemporaryURL(ctx, acct, id)
	if err != nil {
		t.Fatal(err)
	}
	if time.Until(exp) < 3*time.Hour || time.Until(exp) > 4*time.Hour {
		t.Fatalf("unexpected expiry %v", exp)
	}
	resp, err := http.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !bytes.Equal(got, data) {
		t.Fatal("temporary link content mismatch")
	}

	used, total, err := c.Quota(ctx, acct)
	if err != nil || used != 1000 || total <= used {
		t.Fatalf("quota used=%d total=%d err=%v", used, total, err)
	}

	if err := c.Delete(ctx, acct, id); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, acct, id); err != nil {
		t.Fatalf("deleting a missing file should succeed: %v", err)
	}
	if _, _, err := c.TemporaryURL(ctx, acct, id); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
}

func TestUploadEscapesNonASCIIPathInHeader(t *testing.T) {
	var header string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			_, _ = io.WriteString(w, `{"access_token":"at","expires_in":3600}`)
		case "/2/files/get_metadata":
			w.WriteHeader(409)
			_, _ = io.WriteString(w, `{"error_summary":"path/not_found/"}`)
		case "/2/files/upload":
			header = r.Header.Get("Dropbox-API-Arg")
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = io.WriteString(w, `{".tag":"file","id":"id:1","size":1}`)
		}
	}))
	defer srv.Close()
	c := dropbox.New(dropbox.Config{APIURL: srv.URL, ContentURL: srv.URL})
	if _, err := c.Upload(context.Background(), provider.Account{RefreshToken: "rt"}, "/média/😀.jpg", strings.NewReader("x"), 1); err != nil {
		t.Fatal(err)
	}
	for _, r := range header {
		if r > 0x7f {
			t.Fatalf("non-ASCII in Dropbox-API-Arg: %s", header)
		}
	}
	if !strings.Contains(header, `\u00e9`) || !strings.Contains(header, `\ud83d\ude00`) {
		t.Fatalf("unexpected escaping: %s", header)
	}
}
