package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"unicloud/internal/auth"
	"unicloud/internal/blobstore"
	"unicloud/internal/crypto"
	"unicloud/internal/db/dbq"
	httpapi "unicloud/internal/http"
	"unicloud/internal/media"
	"unicloud/internal/media/mediatest"
	"unicloud/internal/provider"
	"unicloud/internal/provider/dropbox"
	"unicloud/internal/provider/dropbox/dropboxtest"
	"unicloud/internal/testdb"
	"unicloud/internal/worker"
)

type testServer struct {
	t       *testing.T
	url     string
	fake    *dropboxtest.Fake
	workers *worker.Pool
	q       *dbq.Queries
	blobs   blobstore.BlobStore
}

func newTestServer(t *testing.T, maxUpload int64) *testServer {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := testdb.New(t)
	q := dbq.New(pool)

	fake := dropboxtest.New()
	dbxSrv := httptest.NewServer(fake)
	t.Cleanup(dbxSrv.Close)
	fake.BaseURL = dbxSrv.URL

	ts := &testServer{t: t, fake: fake, q: q}
	// The API server URL is needed for the redirect URI, so start it first
	// with a handler we fill in below.
	var handler http.Handler
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(api.Close)
	ts.url = api.URL

	dbx := dropbox.New(dropbox.Config{
		AppKey: fake.AppKey, AppSecret: fake.AppSecret,
		RedirectURI:  api.URL + "/api/providers/dropbox/callback",
		AuthorizeURL: dbxSrv.URL + "/oauth2/authorize", APIURL: dbxSrv.URL, ContentURL: dbxSrv.URL,
	})
	providers := provider.Registry{dropbox.Name: dbx}
	box, _ := crypto.NewBox(bytes.Repeat([]byte{1}, 32))
	accounts := provider.NewAccounts(q, box)
	blobs, err := blobstore.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ts.blobs = blobs
	pipe := worker.NewPipeline(log, q, blobs, accounts, providers, &media.Processor{FFmpeg: "ffmpeg", FFprobe: "ffprobe"})
	ts.workers = worker.NewPool(log, worker.NewPGSource(q, 5), pipe, worker.Config{})

	srv := httpapi.NewServer(log, httpapi.Options{
		FrontendURL: "http://frontend.test", MaxUploadBytes: maxUpload,
	}, httpapi.Deps{
		Signer: auth.NewSigner(bytes.Repeat([]byte{2}, 32)), Accounts: accounts,
		Providers: providers, Connectors: map[string]provider.Connector{dropbox.Name: dbx}, Media: media.NewService(log, q, blobs, accounts, providers),
	})
	handler, err = srv.Handler()
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

// drain runs the worker until no jobs are left.
func (ts *testServer) drain() {
	ts.t.Helper()
	for {
		worked, err := ts.workers.ProcessNext(context.Background())
		if err != nil {
			ts.t.Fatal(err)
		}
		if !worked {
			return
		}
	}
}

type client struct {
	t    *testing.T
	ts   *testServer
	http *http.Client
}

func (ts *testServer) client() *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: ts.t, ts: ts, http: &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *client) do(method, path string, body io.Reader, contentType string) (*http.Response, []byte) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.ts.url+path, body)
	if err != nil {
		c.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func (c *client) json(method, path string, in any) (*http.Response, []byte) {
	c.t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	return c.do(method, path, body, "application/json")
}

// link runs the Dropbox OAuth flow against the fake.
func (c *client) link() *client {
	c.t.Helper()
	resp, body := c.json("GET", "/api/providers/dropbox/connect", nil)
	if resp.StatusCode != 200 {
		c.t.Fatalf("connect: %d %s", resp.StatusCode, body)
	}
	var cr struct{ URL string }
	_ = json.Unmarshal(body, &cr)
	// "Approve" at Dropbox: the fake redirects to our callback.
	authResp, err := c.http.Get(cr.URL)
	if err != nil {
		c.t.Fatal(err)
	}
	_ = authResp.Body.Close()
	cb := authResp.Header.Get("Location")
	cbResp, err := c.http.Get(cb)
	if err != nil {
		c.t.Fatal(err)
	}
	_ = cbResp.Body.Close()
	if loc := cbResp.Header.Get("Location"); loc != "http://frontend.test/library?connect=connected" {
		c.t.Fatalf("callback redirected to %q", loc)
	}
	return c
}

type mediaJSON struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	HasThumbnail bool   `json:"hasThumbnail"`
	Filename     string `json:"filename"`
}

func (c *client) upload(name string, data []byte) (*http.Response, []byte) {
	c.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("files", name)
	_, _ = fw.Write(data)
	_ = mw.Close()
	return c.do("POST", "/api/media/upload", &buf, mw.FormDataContentType())
}

func (c *client) uploadOK(name string, data []byte) mediaJSON {
	c.t.Helper()
	resp, body := c.upload(name, data)
	if resp.StatusCode != 201 {
		c.t.Fatalf("upload: %d %s", resp.StatusCode, body)
	}
	var ur struct {
		Items []struct {
			Media     mediaJSON `json:"media"`
			Duplicate bool      `json:"duplicate"`
		} `json:"items"`
	}
	_ = json.Unmarshal(body, &ur)
	return ur.Items[0].Media
}

func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	var e struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if err := json.Unmarshal(body, &e); err != nil || e.Error.Code == "" || e.Error.Message == "" {
		t.Fatalf("not the standard error shape: %s", body)
	}
	return e.Error.Code
}

func TestNoAccountEndpoints(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	c := ts.client()
	for _, p := range []string{"/api/me", "/api/auth/login", "/api/auth/register"} {
		if resp, _ := c.do("GET", p, nil, ""); resp.StatusCode != 404 {
			t.Errorf("GET %s: %d, want 404", p, resp.StatusCode)
		}
	}
	// Every endpoint works without any cookie or credentials.
	if resp, body := c.do("GET", "/api/media", nil, ""); resp.StatusCode != 200 || resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("list media: %d %s", resp.StatusCode, body)
	}
}

func TestOAuthCallbackRejectsBadState(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	c := ts.client()
	for _, q := range []string{
		"code=x&state=forged.state",
		"code=x",
		"error=access_denied&state=whatever",
	} {
		resp, _ := c.do("GET", "/api/providers/dropbox/callback?"+q, nil, "")
		loc, _ := url.Parse(resp.Header.Get("Location"))
		if resp.StatusCode != 302 || loc.Query().Get("connect") == "connected" {
			t.Errorf("callback?%s: %d -> %s", q, resp.StatusCode, loc)
		}
	}
	_, body := c.do("GET", "/api/providers/account", nil, "")
	if !strings.Contains(string(body), `"linked":false`) {
		t.Fatalf("account linked by a bad callback: %s", body)
	}
	if resp, body := c.do("GET", "/api/providers/account/quota", nil, ""); resp.StatusCode != 404 || errorCode(t, body) != "not_linked" {
		t.Fatalf("quota without account: %d %s", resp.StatusCode, body)
	}
}

func TestConnectUnknownProvider(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	c := ts.client()
	resp, body := c.json("GET", "/api/providers/nope/connect", nil)
	if resp.StatusCode != 404 || errorCode(t, body) != "unknown_provider" {
		t.Fatalf("connect unknown provider: %d %s", resp.StatusCode, body)
	}
}

func TestProviderAccountLinkAndUnlink(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	c := ts.client().link()
	_, body := c.do("GET", "/api/providers/account", nil, "")
	var acct struct {
		Linked      bool
		DisplayName string
		Status      string
	}
	_ = json.Unmarshal(body, &acct)
	if !acct.Linked || acct.Status != "active" || strings.Contains(string(body), "quota") {
		t.Fatalf("account: %s", body)
	}
	resp, body := c.do("GET", "/api/providers/account/quota", nil, "")
	var quota struct{ UsedBytes, TotalBytes int64 }
	_ = json.Unmarshal(body, &quota)
	if resp.StatusCode != 200 || quota.TotalBytes == 0 {
		t.Fatalf("quota: %d %s", resp.StatusCode, body)
	}

	ctx := context.Background()
	ready := c.uploadOK("ready.jpg", mediatest.JPEG(t, 20, 20, 0, time.Time{}))
	ts.drain()
	readyID, err := uuid.Parse(ready.ID)
	if err != nil {
		t.Fatal(err)
	}
	derivs, err := ts.q.ListDerivatives(ctx, readyID)
	if err != nil || len(derivs) == 0 {
		t.Fatalf("ready media derivatives: %v, err=%v", derivs, err)
	}
	var derivativeKeys []string
	for _, d := range derivs {
		derivativeKeys = append(derivativeKeys, d.BlobKey)
	}
	pending := c.uploadOK("pending.jpg", mediatest.JPEG(t, 21, 20, 0, time.Time{}))
	pendingKey := "staging/" + pending.ID
	if ts.fake.FileCount() != 1 {
		t.Fatalf("Dropbox files before unlink = %d, want 1", ts.fake.FileCount())
	}

	// Revoked at Dropbox: the account endpoint never calls Dropbox, so it
	// stays active until a Dropbox call (here: quota) notices.
	ts.fake.RevokeAll()
	_, body = c.do("GET", "/api/providers/account", nil, "")
	if !strings.Contains(string(body), `"status":"active"`) {
		t.Fatalf("account before any Dropbox call: %s", body)
	}
	if resp, body := c.do("GET", "/api/providers/account/quota", nil, ""); resp.StatusCode != 409 || errorCode(t, body) != "needs_reauth" {
		t.Fatalf("quota after revoke: %d %s", resp.StatusCode, body)
	}
	_, body = c.do("GET", "/api/providers/account", nil, "")
	if !strings.Contains(string(body), `"status":"needs_reauth"`) {
		t.Fatalf("after revoke: %s", body)
	}

	if resp, _ := c.do("DELETE", "/api/providers/account", nil, ""); resp.StatusCode != 204 {
		t.Fatalf("unlink: %d", resp.StatusCode)
	}
	if _, err := ts.q.GetProviderAccount(ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("provider account after unlink: err=%v, want no row", err)
	}
	rows, err := ts.q.ListMedia(ctx, dbq.ListMediaParams{RowLimit: 1})
	if err != nil || len(rows) != 0 {
		t.Fatalf("media rows after unlink = %d, err=%v; want 0", len(rows), err)
	}
	derivs, err = ts.q.ListDerivatives(ctx, readyID)
	if err != nil || len(derivs) != 0 {
		t.Fatalf("derivative rows after unlink = %d, err=%v; want 0", len(derivs), err)
	}
	if resp, body := c.do("GET", "/api/media", nil, ""); resp.StatusCode != 200 {
		t.Fatalf("list media after unlink: %d %s", resp.StatusCode, body)
	} else {
		var library struct {
			Items []mediaJSON `json:"items"`
		}
		if err := json.Unmarshal(body, &library); err != nil || len(library.Items) != 0 {
			t.Fatalf("library after unlink = %s, err=%v; want empty", body, err)
		}
	}
	for _, key := range append(derivativeKeys, pendingKey) {
		rc, err := ts.blobs.Get(ctx, key)
		if !errors.Is(err, blobstore.ErrNotFound) {
			if rc != nil {
				_ = rc.Close()
			}
			t.Errorf("blob %q still exists after unlink (err=%v)", key, err)
		}
	}
	if ts.fake.FileCount() != 1 {
		t.Fatalf("Dropbox files after unlink = %d, want 1", ts.fake.FileCount())
	}
	if resp, body := c.do("DELETE", "/api/providers/account", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("second unlink: %d %s", resp.StatusCode, body)
	}
}

func TestUploadValidation(t *testing.T) {
	ts := newTestServer(t, 64<<10)
	notLinked := ts.client()
	if resp, body := notLinked.upload("a.jpg", mediatest.JPEG(t, 8, 8, 0, time.Time{})); resp.StatusCode != 409 || errorCode(t, body) != "not_linked" {
		t.Fatalf("not linked: %d %s", resp.StatusCode, body)
	}

	c := ts.client().link()
	if resp, body := c.upload("notes.txt", []byte("hello, I am not a photo")); resp.StatusCode != 415 {
		t.Fatalf("text file: %d %s", resp.StatusCode, body)
	}
	if resp, body := c.upload("big.jpg", bytes.Repeat([]byte{0xff, 0xd8, 0xff}, 40<<10)); resp.StatusCode != 413 || errorCode(t, body) != "too_large" {
		t.Fatalf("too large: %d %s", resp.StatusCode, body)
	}
	if resp, body := c.do("POST", "/api/media/upload", strings.NewReader("garbage"), "multipart/form-data; boundary=x"); resp.StatusCode != 400 {
		t.Fatalf("malformed: %d %s", resp.StatusCode, body)
	}

	// Duplicate content returns the existing item.
	data := mediatest.JPEG(t, 20, 20, 0, time.Time{})
	first := c.uploadOK("one.jpg", data)
	resp, body := c.upload("two.jpg", data)
	if resp.StatusCode != 201 || !strings.Contains(string(body), `"duplicate":true`) || !strings.Contains(string(body), first.ID) {
		t.Fatalf("duplicate: %d %s", resp.StatusCode, body)
	}
}

func TestListPaginationAndUnlinkClearsLibrary(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	c := ts.client().link()
	var ids []string
	for i := range 3 {
		ids = append(ids, c.uploadOK("p.jpg", mediatest.JPEG(t, 10+i, 10, 0, time.Time{})).ID)
	}

	// Pending items have no original yet.
	resp, body := c.do("GET", "/api/media/"+ids[0]+"/original", nil, "")
	if resp.StatusCode != 409 || errorCode(t, body) != "not_ready" {
		t.Fatalf("pending original: %d %s", resp.StatusCode, body)
	}
	ts.drain()

	seen := map[string]bool{}
	cursor := ""
	pages := 0
	for {
		path := "/api/media?limit=2"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		_, body := c.do("GET", path, nil, "")
		var page struct {
			Items      []mediaJSON
			NextCursor string
		}
		_ = json.Unmarshal(body, &page)
		for _, m := range page.Items {
			if seen[m.ID] {
				t.Fatalf("item %s returned twice", m.ID)
			}
			seen[m.ID] = true
			if m.Status != "ready" || !m.HasThumbnail {
				t.Fatalf("item not processed: %+v", m)
			}
		}
		pages++
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if len(seen) != 3 || pages != 2 {
		t.Fatalf("saw %d items over %d pages", len(seen), pages)
	}
	if resp, body := c.do("GET", "/api/media?cursor=bogus", nil, ""); resp.StatusCode != 400 {
		t.Fatalf("bad cursor: %d %s", resp.StatusCode, body)
	}

	// Ready original redirects to the provider's temporary link.
	resp, _ = c.do("GET", "/api/media/"+ids[0]+"/original", nil, "")
	if resp.StatusCode != 302 || !strings.HasPrefix(resp.Header.Get("Location"), ts.fake.BaseURL+"/download/") {
		t.Fatalf("original: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Thumbnails are cacheable forever.
	resp, _ = c.do("GET", "/api/media/"+ids[0]+"/thumbnail", nil, "")
	if !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("thumbnail headers: %v", resp.Header)
	}

	// Delete removes the file from Dropbox too.
	before := ts.fake.FileCount()
	if resp, _ := c.do("DELETE", "/api/media/"+ids[0], nil, ""); resp.StatusCode != 204 {
		t.Fatal("delete failed")
	}
	if ts.fake.FileCount() != before-1 {
		t.Fatal("remote file not deleted")
	}
	if resp, _ := c.do("GET", "/api/media/"+ids[0]+"/thumbnail", nil, ""); resp.StatusCode != 404 {
		t.Fatal("thumbnail still served after delete")
	}

	// Unlink clears the library but leaves remote originals in Dropbox.
	remoteFiles := ts.fake.FileCount()
	if resp, _ := c.do("DELETE", "/api/providers/account", nil, ""); resp.StatusCode != 204 {
		t.Fatal("unlink failed")
	}
	if ts.fake.FileCount() != remoteFiles {
		t.Fatal("unlink removed a remote Dropbox file")
	}
	resp, body = c.do("GET", "/api/media/"+ids[1]+"/original", nil, "")
	if resp.StatusCode != 404 || errorCode(t, body) != "not_found" {
		t.Fatalf("original after unlink: %d %s", resp.StatusCode, body)
	}
	if resp, _ := c.do("GET", "/api/media/"+ids[1]+"/thumbnail", nil, ""); resp.StatusCode != 404 {
		t.Fatal("thumbnail still served after unlink")
	}
	// Re-linking starts with an empty library.
	c.link()
	if resp, _ := c.do("GET", "/api/media/"+ids[1]+"/original", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("old original after relink: %d", resp.StatusCode)
	}
}
