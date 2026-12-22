package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"petty/internal/auth"
	"petty/internal/blobstore"
	"petty/internal/crypto"
	"petty/internal/db/dbq"
	httpapi "petty/internal/http"
	"petty/internal/media"
	"petty/internal/media/mediatest"
	"petty/internal/provider"
	"petty/internal/provider/providertest"
	"petty/internal/testdb"
	"petty/internal/worker"
)

type testServer struct {
	t       *testing.T
	url     string
	storage *providertest.Mock
	second  *providertest.Mock
	workers *worker.Pool
	q       *dbq.Queries
	blobs   blobstore.BlobStore
}

func newTestServer(t *testing.T, maxUpload int64) *testServer {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := testdb.New(t)
	q := dbq.New(pool)

	// An in-memory provider registered as "dropbox", the only name the API
	// spec accepts today.
	storage, second := providertest.New(), providertest.New()
	ts := &testServer{t: t, storage: storage, second: second, q: q}
	providers := provider.Registry{providerName: storage, secondProvider: second}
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
		Signer: auth.NewSigner(bytes.Repeat([]byte{2}, 32)), Q: q, Accounts: accounts,
		Providers: providers, Connectors: map[string]provider.Connector{providerName: storage, secondProvider: second}, Media: media.NewService(log, q, blobs, accounts, providers),
	})
	handler, err := srv.Handler()
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(handler)
	t.Cleanup(api.Close)
	ts.url = api.URL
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

func (ts *testServer) client() *client { return ts.clientAs("user-1") }

func (ts *testServer) clientAs(sub string) *client {
	c := ts.anon()
	tok, err := auth.NewSigner(bytes.Repeat([]byte{2}, 32)).Sign(struct {
		Sub string `json:"sub"`
	}{Sub: sub}, time.Hour)
	if err != nil {
		ts.t.Fatal(err)
	}
	u, err := url.Parse(ts.url)
	if err != nil {
		ts.t.Fatal(err)
	}
	c.http.Jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: tok, Path: "/"}})
	return c
}

func (ts *testServer) anon() *client {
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

// The names the mocks are registered as.
const (
	providerName   = "dropbox"
	secondProvider = "second"
)

func (c *client) link() *client { return c.linkTo(providerName) }

// linkTo runs the OAuth flow: connect, then the provider's redirect back to
// our callback (the mock's authorize URL already carries code and state).
func (c *client) linkTo(name string) *client {
	c.t.Helper()
	resp, body := c.json("GET", "/api/providers/"+name+"/connect", nil)
	if resp.StatusCode != 200 {
		c.t.Fatalf("connect: %d %s", resp.StatusCode, body)
	}
	var cr struct{ URL string }
	_ = json.Unmarshal(body, &cr)
	authURL, err := url.Parse(cr.URL)
	if err != nil {
		c.t.Fatal(err)
	}
	cbResp, _ := c.do("GET", "/api/providers/"+name+"/callback?"+authURL.RawQuery, nil, "")
	if loc := cbResp.Header.Get("Location"); loc != "http://frontend.test/library?connect=connected" {
		c.t.Fatalf("callback redirected to %q", loc)
	}
	return c
}

type accountJSON struct {
	ID          string `json:"id"`
	Provider    string `json:"provider"`
	DisplayName string `json:"displayName"`
	Status      string `json:"status"`
}

func (c *client) accounts() []accountJSON {
	c.t.Helper()
	resp, body := c.do("GET", "/api/providers/accounts", nil, "")
	if resp.StatusCode != 200 {
		c.t.Fatalf("accounts: %d %s", resp.StatusCode, body)
	}
	var list struct {
		Accounts []accountJSON `json:"accounts"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		c.t.Fatal(err)
	}
	return list.Accounts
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

func TestUsersDoNotShareLibrary(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	owner := ts.client()
	owner.link()
	item := owner.uploadOK("mine.jpg", mediatest.JPEG(t, 8, 8, 0, time.Time{}))

	other := ts.clientAs("user-2")
	if accounts := other.accounts(); len(accounts) != 0 {
		t.Fatalf("other user sees %d accounts", len(accounts))
	}
	if resp, body := other.do("GET", "/api/media/"+item.ID, nil, ""); resp.StatusCode != 404 {
		t.Fatalf("other user get media: %d %s", resp.StatusCode, body)
	}
	if resp, body := other.do("GET", "/api/providers/accounts/"+owner.accounts()[0].ID+"/quota", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("other user quota: %d %s", resp.StatusCode, body)
	}
}

func TestMe(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	c := ts.anon()
	tok, err := auth.NewSigner(bytes.Repeat([]byte{2}, 32)).Sign(struct {
		Sub   string `json:"sub"`
		Email string `json:"email"`
		Name  string `json:"name"`
	}{Sub: "user-1", Email: "a@b.c", Name: "Ada"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(ts.url)
	if err != nil {
		t.Fatal(err)
	}
	c.http.Jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: tok, Path: "/"}})
	resp, body := c.do("GET", "/api/me", nil, "")
	if resp.StatusCode != 200 {
		t.Fatalf("me: %d %s", resp.StatusCode, body)
	}
	var me struct{ Email, Name string }
	if err := json.Unmarshal(body, &me); err != nil || me.Email != "a@b.c" || me.Name != "Ada" {
		t.Fatalf("me body: %s", body)
	}
}

func TestNoAccountEndpoints(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	anon := ts.anon()
	for _, p := range []string{"/api/me", "/api/auth/login", "/api/media"} {
		if resp, body := anon.do("GET", p, nil, ""); resp.StatusCode != 401 || errorCode(t, body) != "unauthorized" {
			t.Errorf("GET %s: %d %s, want 401 unauthorized", p, resp.StatusCode, body)
		}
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
	if accounts := c.accounts(); len(accounts) != 0 {
		t.Fatalf("account linked by a bad callback: %+v", accounts)
	}
	if resp, body := c.do("GET", "/api/providers/accounts/"+uuid.NewString()+"/quota", nil, ""); resp.StatusCode != 404 || errorCode(t, body) != "not_linked" {
		t.Fatalf("quota without account: %d %s", resp.StatusCode, body)
	}
}

// An OAuth callback minted for one user's connect flow must not link the
// account when replayed in another user's browser (account-linking CSRF).
func TestOAuthCallbackRejectsOtherUsersState(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	attacker, victim := ts.clientAs("attacker"), ts.clientAs("victim")
	resp, body := attacker.json("GET", "/api/providers/"+providerName+"/connect", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("connect: %d %s", resp.StatusCode, body)
	}
	var cr struct{ URL string }
	_ = json.Unmarshal(body, &cr)
	authURL, err := url.Parse(cr.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp, _ = victim.do("GET", "/api/providers/"+providerName+"/callback?"+authURL.RawQuery, nil, "")
	if loc, _ := url.Parse(resp.Header.Get("Location")); resp.StatusCode != 302 || loc.Query().Get("connect") != "error" {
		t.Fatalf("replayed callback: %d -> %s", resp.StatusCode, loc)
	}
	if accounts := victim.accounts(); len(accounts) != 0 {
		t.Fatalf("attacker's account linked to victim: %+v", accounts)
	}
	if accounts := attacker.accounts(); len(accounts) != 0 {
		t.Fatalf("account linked to attacker: %+v", accounts)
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
	accounts := c.accounts()
	if len(accounts) != 1 || accounts[0].Status != "active" || accounts[0].Provider != providerName {
		t.Fatalf("accounts: %+v", accounts)
	}
	acct := "/api/providers/accounts/" + accounts[0].ID
	resp, body := c.do("GET", acct+"/quota", nil, "")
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
	if ts.storage.FileCount() != 1 {
		t.Fatalf("remote files before unlink = %d, want 1", ts.storage.FileCount())
	}

	// Revoked at the provider: the account endpoint never calls it, so it
	// stays active until a provider call (here: quota) notices.
	ts.storage.RevokeAll()
	if s := c.accounts()[0].Status; s != "active" {
		t.Fatalf("account before any provider call: %s", s)
	}
	if resp, body := c.do("GET", acct+"/quota", nil, ""); resp.StatusCode != 409 || errorCode(t, body) != "needs_reauth" {
		t.Fatalf("quota after revoke: %d %s", resp.StatusCode, body)
	}
	if s := c.accounts()[0].Status; s != "needs_reauth" {
		t.Fatalf("after revoke: %s", s)
	}

	if resp, _ := c.do("DELETE", acct, nil, ""); resp.StatusCode != 204 {
		t.Fatalf("unlink: %d", resp.StatusCode)
	}
	if accounts := c.accounts(); len(accounts) != 0 {
		t.Fatalf("accounts after unlink: %+v", accounts)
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
	if ts.storage.FileCount() != 1 {
		t.Fatalf("remote files after unlink = %d, want 1", ts.storage.FileCount())
	}
	if resp, body := c.do("DELETE", acct, nil, ""); resp.StatusCode != 404 {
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
	if resp.StatusCode != 302 || !strings.HasPrefix(resp.Header.Get("Location"), providertest.DownloadURL) {
		t.Fatalf("original: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Thumbnails are cacheable forever.
	resp, _ = c.do("GET", "/api/media/"+ids[0]+"/thumbnail", nil, "")
	if !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("thumbnail headers: %v", resp.Header)
	}

	// Delete removes the file from the provider too.
	before := ts.storage.FileCount()
	if resp, _ := c.do("DELETE", "/api/media/"+ids[0], nil, ""); resp.StatusCode != 204 {
		t.Fatal("delete failed")
	}
	if ts.storage.FileCount() != before-1 {
		t.Fatal("remote file not deleted")
	}
	if resp, _ := c.do("GET", "/api/media/"+ids[0]+"/thumbnail", nil, ""); resp.StatusCode != 404 {
		t.Fatal("thumbnail still served after delete")
	}

	// Unlink clears the library but leaves remote originals at the provider.
	remoteFiles := ts.storage.FileCount()
	if resp, _ := c.do("DELETE", "/api/providers/accounts/"+c.accounts()[0].ID, nil, ""); resp.StatusCode != 204 {
		t.Fatal("unlink failed")
	}
	if ts.storage.FileCount() != remoteFiles {
		t.Fatal("unlink removed a remote file")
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

func TestListProviders(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	_, body := ts.client().do("GET", "/api/providers", nil, "")
	var list struct {
		Providers []string `json:"providers"`
	}
	if err := json.Unmarshal(body, &list); err != nil || !slices.Equal(list.Providers, []string{providerName, secondProvider}) {
		t.Fatalf("providers: %s err=%v", body, err)
	}
}

func TestUploadRoutesAcrossAccounts(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	c := ts.client().link().linkTo(secondProvider)
	accounts := c.accounts()
	if len(accounts) != 2 || accounts[0].Provider != providerName || accounts[1].Provider != secondProvider {
		t.Fatalf("accounts: %+v", accounts)
	}

	// The first account fills up, so the next upload goes to the second.
	inFirst := c.uploadOK("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	ts.drain()
	ts.storage.SetCapacity(ts.storage.Used())
	inSecond := c.uploadOK("b.jpg", mediatest.JPEG(t, 17, 16, 0, time.Time{}))
	ts.drain()
	if ts.storage.FileCount() != 1 || ts.second.FileCount() != 1 {
		t.Fatalf("remote files = %d, %d; want 1, 1", ts.storage.FileCount(), ts.second.FileCount())
	}

	// Originals are served and deleted by the account holding them.
	for _, id := range []string{inFirst.ID, inSecond.ID} {
		if resp, body := c.do("GET", "/api/media/"+id+"/original", nil, ""); resp.StatusCode != 302 {
			t.Fatalf("original %s: %d %s", id, resp.StatusCode, body)
		}
	}
	if resp, _ := c.do("DELETE", "/api/media/"+inSecond.ID, nil, ""); resp.StatusCode != 204 {
		t.Fatal("delete failed")
	}
	if ts.storage.FileCount() != 1 || ts.second.FileCount() != 0 {
		t.Fatalf("after delete: remote files = %d, %d; want 1, 0", ts.storage.FileCount(), ts.second.FileCount())
	}
}

func TestUploadRejectedWhenNothingFits(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	c := ts.client().link()
	ts.storage.SetCapacity(10)

	resp, body := c.upload("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	if resp.StatusCode != 507 || errorCode(t, body) != "storage_full" {
		t.Fatalf("upload: %d %s", resp.StatusCode, body)
	}
	_, body = c.do("GET", "/api/media", nil, "")
	if strings.Contains(string(body), "a.jpg") {
		t.Fatalf("rejected file is in the library: %s", body)
	}

	// Space appears: the same file is accepted.
	ts.storage.SetCapacity(1 << 30)
	c.uploadOK("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
}

func TestUploadCheck(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	c := ts.client()
	if resp, body := c.json("POST", "/api/media/upload/check", map[string]any{"sizes": []int{1}}); resp.StatusCode != 409 || errorCode(t, body) != "not_linked" {
		t.Fatalf("not linked: %d %s", resp.StatusCode, body)
	}
	c.link()
	ts.storage.SetCapacity(100)

	resp, body := c.json("POST", "/api/media/upload/check", map[string]any{"sizes": []int{150, 60, 60}})
	var check struct {
		Fits []bool `json:"fits"`
	}
	if err := json.Unmarshal(body, &check); err != nil || resp.StatusCode != 200 || !slices.Equal(check.Fits, []bool{false, true, false}) {
		t.Fatalf("check: %d %s", resp.StatusCode, body)
	}
	if resp, _ := c.json("POST", "/api/media/upload/check", map[string]any{"sizes": make([]int, 10001)}); resp.StatusCode != 400 {
		t.Fatalf("too many sizes: %d", resp.StatusCode)
	}
}

func TestUnlinkOneAccountKeepsTheOthers(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	c := ts.client().link().linkTo(secondProvider)
	accounts := c.accounts()

	// One stored file in each account, then one queued for the first.
	inFirst := c.uploadOK("a.jpg", mediatest.JPEG(t, 16, 16, 0, time.Time{}))
	ts.drain()
	ts.storage.SetCapacity(ts.storage.Used())
	inSecond := c.uploadOK("b.jpg", mediatest.JPEG(t, 17, 16, 0, time.Time{}))
	ts.drain()
	ts.storage.SetCapacity(1 << 30)
	queued := c.uploadOK("c.jpg", mediatest.JPEG(t, 18, 16, 0, time.Time{}))

	if resp, _ := c.do("DELETE", "/api/providers/accounts/"+accounts[0].ID, nil, ""); resp.StatusCode != 204 {
		t.Fatal("unlink failed")
	}
	if left := c.accounts(); len(left) != 1 || left[0].ID != accounts[1].ID {
		t.Fatalf("accounts after unlink: %+v", left)
	}
	if resp, _ := c.do("GET", "/api/media/"+inFirst.ID, nil, ""); resp.StatusCode != 404 {
		t.Fatalf("entry for the unlinked account: %d", resp.StatusCode)
	}
	if ts.storage.FileCount() != 1 {
		t.Fatal("unlink removed a remote file")
	}
	if resp, _ := c.do("GET", "/api/media/"+inSecond.ID+"/original", nil, ""); resp.StatusCode != 302 {
		t.Fatalf("original in the remaining account: %d", resp.StatusCode)
	}

	// The queued upload moves to the remaining account.
	ts.drain()
	_, body := c.do("GET", "/api/media/"+queued.ID, nil, "")
	if !strings.Contains(string(body), `"status":"ready"`) || ts.second.FileCount() != 2 {
		t.Fatalf("queued upload: %s, second account files = %d", body, ts.second.FileCount())
	}
}

func TestOriginalStreamedWhenProviderHasNoDirectLinks(t *testing.T) {
	ts := newTestServer(t, 10<<20)
	ts.storage.NoDirectLinks()
	c := ts.client().link()
	data := mediatest.JPEG(t, 30, 20, 0, time.Time{})
	it := c.uploadOK("a.jpg", data)
	ts.drain()

	// /original redirects to the server's own streaming endpoint ...
	resp, _ := c.do("GET", "/api/media/"+it.ID+"/original", nil, "")
	loc := resp.Header.Get("Location")
	if resp.StatusCode != 302 || loc != "/api/media/"+it.ID+"/original/content" {
		t.Fatalf("original: %d -> %q", resp.StatusCode, loc)
	}
	// ... which streams the bytes with the item's type.
	resp, body := c.do("GET", loc, nil, "")
	if resp.StatusCode != 200 || !bytes.Equal(body, data) || resp.Header.Get("Content-Type") != "image/jpeg" ||
		resp.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("content: %d %d bytes %v", resp.StatusCode, len(body), resp.Header)
	}
	// Range requests are passed through (videos can seek).
	req, _ := http.NewRequest("GET", ts.url+loc, nil)
	req.Header.Set("Range", "bytes=2-5")
	rr, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(rr.Body)
	_ = rr.Body.Close()
	if rr.StatusCode != 206 || !bytes.Equal(part, data[2:6]) || rr.Header.Get("Content-Range") != fmt.Sprintf("bytes 2-5/%d", len(data)) {
		t.Fatalf("range: %d %q %q", rr.StatusCode, part, rr.Header.Get("Content-Range"))
	}
	if resp, _ := c.do("GET", "/api/media/"+uuid.NewString()+"/original/content", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("unknown id: %d", resp.StatusCode)
	}
}
