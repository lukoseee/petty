package gdrive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"petty/internal/changes"
	"petty/internal/config"
	"petty/internal/provider"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

type file struct {
	id, name, parent string
	data             []byte
	trashed          bool
	byUser           bool // created outside the app (isAppAuthorized false)
}

// drive is a minimal stand-in for Google's OAuth and Drive v3 endpoints.
type drive struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	files    map[string]*file // by id
	seq      int
	free     int64
	uploads  map[string]*upload // resumable sessions
	channels map[string]string  // channel id -> resourceId
	stopped  []string
	lastAuth string
	gotRange string
}

type upload struct {
	name, parent string
	size         int64
	data         []byte
}

func newDrive(t *testing.T) *drive {
	d := &drive{t: t, files: map[string]*file{}, free: 1 << 30, uploads: map[string]*upload{}, channels: map[string]string{}}
	d.srv = httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *drive) client() *Client {
	c := New(config.OAuthApp{ClientID: "id", ClientSecret: "secret", RedirectURI: "http://app/cb"}, nopStore{})
	c.authURL, c.tokenURL, c.revokeURL = d.srv.URL+"/auth", d.srv.URL+"/token", d.srv.URL+"/revoke"
	c.apiURL, c.uploadURL = d.srv.URL+"/drive/v3", d.srv.URL+"/upload/drive/v3"
	c.chunkSize = 256 << 10
	return c
}

type nopStore struct{}

func (nopStore) SaveRefreshToken(context.Context, uuid.UUID, string) error { return nil }

func gerr(w http.ResponseWriter, status int, reason string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
		"code": status, "message": reason, "errors": []any{map[string]any{"reason": reason}},
	}})
}

func (d *drive) newID() string { d.seq++; return fmt.Sprintf("f%d", d.seq) }

func (d *drive) used() (n int64) {
	for _, f := range d.files {
		n += int64(len(f.data))
	}
	return n
}

func fileJSON(f *file) map[string]any {
	return map[string]any{"id": f.id, "name": f.name, "size": strconv.Itoa(len(f.data)), "parents": []string{f.parent}, "trashed": f.trashed}
}

func (d *drive) serve(w http.ResponseWriter, r *http.Request) {
	// Folder searches take a moment, like real Drive, so parallel callers
	// overlap (outside the lock).
	if strings.Contains(r.URL.Query().Get("q"), "mimeType = '"+folderMIME+"'") {
		time.Sleep(20 * time.Millisecond)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	p := r.URL.Path
	switch {
	case p == "/token":
		_ = r.ParseForm()
		if r.PostForm.Get("refresh_token") == "revoked" {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "a", "expires_in": 3600, "refresh_token": "r-new"})
		return
	case p == "/revoke":
		return
	case strings.HasPrefix(p, "/session/"):
		d.chunk(w, r, strings.TrimPrefix(p, "/session/"))
		return
	}
	if r.Header.Get("Authorization") != "Bearer a" {
		gerr(w, 401, "authError")
		return
	}
	d.lastAuth = r.Header.Get("Authorization")
	q := r.URL.Query()
	switch {
	case p == "/drive/v3/about" && strings.Contains(q.Get("fields"), "user"):
		_ = json.NewEncoder(w).Encode(map[string]any{"user": map[string]any{"displayName": "Ada", "emailAddress": "ada@example.com", "permissionId": "perm-1"}})
	case p == "/drive/v3/about":
		_ = json.NewEncoder(w).Encode(map[string]any{"storageQuota": map[string]any{"limit": "15000", "usage": strconv.FormatInt(d.used(), 10)}})
	case p == "/drive/v3/files" && r.Method == http.MethodGet:
		var out []any
		query := q.Get("q")
		for _, f := range d.files {
			switch {
			case strings.Contains(query, "mimeType = 'application/vnd.google-apps.folder'"):
				if strings.Contains(query, "name = '"+f.name+"'") && f.data == nil && !f.trashed {
					out = append(out, map[string]any{"id": f.id, "name": f.name, "isAppAuthorized": !f.byUser})
				}
			case strings.Contains(query, "'"+f.parent+"' in parents") && !f.trashed && f.data != nil:
				if !strings.Contains(query, "name = ") || strings.Contains(query, "name = '"+f.name+"'") {
					out = append(out, fileJSON(f))
				}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"files": out})
	case p == "/drive/v3/files" && r.Method == http.MethodPost:
		id := d.newID()
		d.files[id] = &file{id: id, name: FolderName, parent: "root"}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
	case p == "/upload/drive/v3/files" && q.Get("uploadType") == "resumable":
		var meta struct {
			Name    string   `json:"name"`
			Parents []string `json:"parents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&meta)
		size, _ := strconv.ParseInt(r.Header.Get("X-Upload-Content-Length"), 10, 64)
		if d.used()+size > d.free {
			gerr(w, 403, "storageQuotaExceeded")
			return
		}
		sid := d.newID()
		d.uploads[sid] = &upload{name: meta.Name, parent: meta.Parents[0], size: size}
		w.Header().Set("Location", d.srv.URL+"/session/"+sid)
	case strings.HasPrefix(p, "/drive/v3/files/") && r.Method == http.MethodGet && q.Get("alt") == "media":
		f := d.files[strings.TrimPrefix(p, "/drive/v3/files/")]
		if f == nil {
			gerr(w, 404, "notFound")
			return
		}
		d.gotRange = r.Header.Get("Range")
		if d.gotRange == "bytes=0-1" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-1/%d", len(f.data)))
			w.WriteHeader(206)
			_, _ = w.Write(f.data[:2])
			return
		}
		_, _ = w.Write(f.data)
	case strings.HasPrefix(p, "/drive/v3/files/") && r.Method == http.MethodGet:
		f := d.files[strings.TrimPrefix(p, "/drive/v3/files/")]
		if f == nil {
			gerr(w, 404, "notFound")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": f.id, "trashed": f.trashed})
	case strings.HasPrefix(p, "/drive/v3/files/") && r.Method == http.MethodPatch:
		f := d.files[strings.TrimPrefix(p, "/drive/v3/files/")]
		if f == nil {
			gerr(w, 404, "notFound")
			return
		}
		var patch struct {
			Name    string `json:"name"`
			Trashed bool   `json:"trashed"`
		}
		_ = json.NewDecoder(r.Body).Decode(&patch)
		if patch.Name != "" {
			f.name = patch.Name
		}
		f.trashed = f.trashed || patch.Trashed
		_ = json.NewEncoder(w).Encode(map[string]any{"id": f.id})
	case p == "/drive/v3/changes/startPageToken":
		_ = json.NewEncoder(w).Encode(map[string]any{"startPageToken": "t1"})
	case p == "/drive/v3/changes" && q.Get("pageToken") == "t1":
		folder := ""
		for _, f := range d.files {
			if f.name == FolderName && !f.byUser {
				folder = f.id
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"newStartPageToken": "t2",
			"changes": []any{
				map[string]any{"fileId": "in", "file": map[string]any{"id": "in", "name": "new.jpg", "size": "5", "parents": []string{folder}}},
				map[string]any{"fileId": "out", "file": map[string]any{"id": "out", "name": "x.jpg", "size": "5", "parents": []string{"root"}}},
				map[string]any{"fileId": "sub", "file": map[string]any{"id": "sub", "name": "Sub", "mimeType": folderMIME, "parents": []string{folder}}},
				map[string]any{"fileId": "gone", "removed": true},
				map[string]any{"fileId": "binned", "file": map[string]any{"id": "binned", "trashed": true}},
			},
		})
	case p == "/drive/v3/changes":
		gerr(w, 400, "invalid")
	case p == "/drive/v3/changes/watch":
		var ch struct {
			ID         string `json:"id"`
			Address    string `json:"address"`
			Token      string `json:"token"`
			Expiration string `json:"expiration"`
		}
		_ = json.NewDecoder(r.Body).Decode(&ch)
		if ch.Address == "" || ch.Token == "" || q.Get("pageToken") == "" {
			gerr(w, 400, "badRequest")
			return
		}
		res := "res-" + ch.ID
		d.channels[ch.ID] = res
		_ = json.NewEncoder(w).Encode(map[string]any{"id": ch.ID, "resourceId": res, "expiration": ch.Expiration})
	case p == "/drive/v3/channels/stop":
		var ch struct{ ID, ResourceID string }
		_ = json.NewDecoder(r.Body).Decode(&ch)
		if d.channels[ch.ID] != ch.ResourceID {
			gerr(w, 404, "notFound")
			return
		}
		delete(d.channels, ch.ID)
		d.stopped = append(d.stopped, ch.ID)
		w.WriteHeader(204)
	default:
		gerr(w, 400, "badRequest")
	}
}

// chunk handles a PUT to a resumable session: 308 until the last byte.
func (d *drive) chunk(w http.ResponseWriter, r *http.Request, sid string) {
	u := d.uploads[sid]
	var start, end, total int64
	if _, err := fmt.Sscanf(r.Header.Get("Content-Range"), "bytes %d-%d/%d", &start, &end, &total); err != nil || u == nil || start != int64(len(u.data)) || (end-start+1)%(256<<10) != 0 && end+1 != total {
		gerr(w, 400, "badRequest")
		return
	}
	b, _ := io.ReadAll(r.Body)
	u.data = append(u.data, b...)
	if int64(len(u.data)) < u.size {
		w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(u.data)-1))
		w.WriteHeader(308)
		return
	}
	id := d.newID()
	d.files[id] = &file{id: id, name: u.name, parent: u.parent, data: u.data}
	_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "size": strconv.Itoa(len(u.data))})
}

func acct() provider.Account {
	return provider.Account{ID: uuid.MustParse("22222222-2222-2222-2222-222222222222"), Provider: Name, RefreshToken: "r0"}
}

func TestAuthorizeURLAndExchange(t *testing.T) {
	d := newDrive(t)
	c := d.client()
	u, _ := url.Parse(c.AuthorizeURL("st", "chal"))
	q := u.Query()
	if q.Get("scope") != scope || q.Get("access_type") != "offline" || q.Get("code_challenge") != "chal" ||
		q.Get("code_challenge_method") != "S256" || !strings.Contains(q.Get("prompt"), "consent") {
		t.Fatalf("authorize URL: %s", u)
	}
	res, err := c.Exchange(context.Background(), "code", "verifier")
	if err != nil {
		t.Fatal(err)
	}
	if res.ExternalAccountID != "perm-1" || res.DisplayName != "Ada (ada@example.com)" || res.RefreshToken != "r-new" {
		t.Fatalf("link result: %+v", res)
	}
}

func TestRevokedRefreshTokenNeedsReauth(t *testing.T) {
	d := newDrive(t)
	a := acct()
	a.RefreshToken = "revoked"
	if _, _, err := d.client().Quota(context.Background(), a); !errors.Is(err, provider.ErrNeedsReauth) {
		t.Fatalf("err = %v, want ErrNeedsReauth", err)
	}
}

func TestUploadIntoFolderAndIdempotency(t *testing.T) {
	d := newDrive(t)
	c := d.client()
	ctx := context.Background()

	small := strings.Repeat("s", 1000)
	id, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader(small), int64(len(small)))
	if err != nil {
		t.Fatal(err)
	}
	f := d.files[id]
	if f == nil || string(f.data) != small || d.files[f.parent].name != FolderName {
		t.Fatalf("stored file: %+v", f)
	}

	// Large file: several 256 KiB chunks, answered with 308 until the last.
	big := strings.Repeat("b", 600<<10)
	bigID, err := c.Upload(ctx, acct(), "/clip.mp4", strings.NewReader(big), int64(len(big)))
	if err != nil || string(d.files[bigID].data) != big {
		t.Fatalf("chunked upload: id=%q err=%v", bigID, err)
	}

	// Same name and size again: reused, and the folder is not created twice.
	again, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader(small), int64(len(small)))
	folders := 0
	for _, f := range d.files {
		if f.name == FolderName {
			folders++
		}
	}
	if err != nil || again != id || folders != 1 {
		t.Fatalf("re-upload: id=%q err=%v folders=%d", again, err, folders)
	}
}

func TestUploadFullDriveIsInsufficientSpace(t *testing.T) {
	d := newDrive(t)
	d.free = 10
	_, err := d.client().Upload(context.Background(), acct(), "/a.jpg", strings.NewReader(strings.Repeat("x", 100)), 100)
	if !errors.Is(err, provider.ErrInsufficientSpace) {
		t.Fatalf("err = %v, want ErrInsufficientSpace", err)
	}
}

func TestQuotaDownloadAndDelete(t *testing.T) {
	d := newDrive(t)
	c := d.client()
	ctx := context.Background()
	id, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("hello"), 5)
	if err != nil {
		t.Fatal(err)
	}
	if used, total, err := c.Quota(ctx, acct()); err != nil || used != 5 || total != 15000 {
		t.Fatalf("quota = %d/%d err=%v", used, total, err)
	}
	if _, _, err := c.TemporaryURL(ctx, acct(), id); !errors.Is(err, provider.ErrNoDirectLink) {
		t.Fatalf("TemporaryURL err = %v, want ErrNoDirectLink", err)
	}
	content, err := c.DownloadRange(ctx, acct(), id, "bytes=0-1")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(content.Body)
	_ = content.Body.Close()
	if string(b) != "he" || content.Status != 206 || content.ContentRange != "bytes 0-1/5" || d.gotRange != "bytes=0-1" {
		t.Fatalf("range download: %q %d %q", b, content.Status, content.ContentRange)
	}
	if err := c.Delete(ctx, acct(), id); err != nil || !d.files[id].trashed {
		t.Fatalf("delete: err=%v trashed=%v", err, d.files[id].trashed)
	}
	if err := c.Delete(ctx, acct(), "missing"); err != nil {
		t.Fatalf("delete missing: %v", err)
	}
}

func TestDeltaFolderOnly(t *testing.T) {
	d := newDrive(t)
	c := d.client()
	ctx := context.Background()
	if _, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("aaa"), 3); err != nil {
		t.Fatal(err)
	}

	first, err := c.Delta(ctx, acct(), "")
	if err != nil {
		t.Fatal(err)
	}
	folder := c.state(acct().ID).folder
	if first.Cursor != folder+"|t1" || len(first.Changes) != 1 || first.Changes[0].Path != "/a.jpg" || first.Changes[0].Size != 3 {
		t.Fatalf("initial delta = %+v", first)
	}

	next, err := c.Delta(ctx, acct(), first.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Change{
		{Path: "/new.jpg", RemoteID: "in", Size: 5},
		{RemoteID: "out", Deleted: true}, // moved out of the folder
		{RemoteID: "gone", Deleted: true},
		{RemoteID: "binned", Deleted: true},
	}
	if next.Cursor != folder+"|t2" || len(next.Changes) != len(want) {
		t.Fatalf("delta = %+v", next)
	}
	for i := range want {
		if next.Changes[i] != want[i] {
			t.Fatalf("change %d = %+v, want %+v", i, next.Changes[i], want[i])
		}
	}

	if _, err := c.Delta(ctx, acct(), folder+"|bad"); !errors.Is(err, provider.ErrCursorReset) {
		t.Fatalf("invalid token: err = %v, want ErrCursorReset", err)
	}
	if _, err := c.Delta(ctx, acct(), "t1"); !errors.Is(err, provider.ErrCursorReset) {
		t.Fatalf("old cursor format: err = %v, want ErrCursorReset", err)
	}
}

// --- webhook ---------------------------------------------------------------

type chanStore struct {
	mu   sync.Mutex
	acct provider.LinkedAccount
}

func (s *chanStore) Get(_ context.Context, id uuid.UUID) (provider.LinkedAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != s.acct.ID {
		return provider.LinkedAccount{}, provider.ErrNotLinked
	}
	return s.acct, nil
}

func (s *chanStore) List(context.Context) ([]provider.LinkedAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return []provider.LinkedAccount{s.acct}, nil
}

func (s *chanStore) SaveSubscriptionWithResource(_ context.Context, _ uuid.UUID, id, res string, exp time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.acct.SubscriptionID, s.acct.SubscriptionResource, s.acct.SubscriptionExpiresAt = id, res, exp
	return nil
}

func (s *chanStore) FindBySubscription(_ context.Context, providerName, id string) (uuid.UUID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if providerName == Name && id != "" && id == s.acct.SubscriptionID {
		return s.acct.ID, nil
	}
	return uuid.Nil, provider.ErrNotLinked
}

type recorder struct {
	mu     sync.Mutex
	events []changes.AccountChanged
}

func (r *recorder) Dispatch(ev changes.AccountChanged) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

func newTestNotifier(t *testing.T) (*Notifier, *drive, *chanStore, *recorder) {
	d := newDrive(t)
	store := &chanStore{acct: provider.LinkedAccount{Account: acct(), Status: provider.StatusActive}}
	rec := &recorder{}
	return NewNotifier(discard, d.client(), store, rec, "https://example.test/webhooks/gdrive", "chan-secret"), d, store, rec
}

func notify(n *Notifier, channelID, token, state string) int {
	r := chi.NewRouter()
	n.RegisterRoutes(r)
	req := httptest.NewRequest(http.MethodPost, WebhookPath, nil)
	req.Header.Set("X-Goog-Channel-ID", channelID)
	req.Header.Set("X-Goog-Channel-Token", token)
	req.Header.Set("X-Goog-Resource-State", state)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code
}

func TestWebhookNotifications(t *testing.T) {
	n, _, store, rec := newTestNotifier(t)
	store.acct.SubscriptionID = "chan-1"
	if code := notify(n, "chan-1", "wrong", "change"); code != 403 {
		t.Fatalf("wrong token: %d, want 403", code)
	}
	if code := notify(n, "chan-1", "chan-secret", "sync"); code != 200 || len(rec.events) != 0 {
		t.Fatalf("sync: %d events=%v", code, rec.events)
	}
	if code := notify(n, "other", "chan-secret", "change"); code != 200 || len(rec.events) != 0 {
		t.Fatalf("unknown channel: %d events=%v", code, rec.events)
	}
	if code := notify(n, "chan-1", "chan-secret", "change"); code != 200 || len(rec.events) != 1 || rec.events[0].ProviderAccountID != store.acct.ID {
		t.Fatalf("change: %d events=%v", code, rec.events)
	}
}

func TestChannelsOpenReplaceAndStop(t *testing.T) {
	n, d, store, _ := newTestNotifier(t)
	ctx := context.Background()
	now := time.Now()
	n.now = func() time.Time { return now }

	if err := n.Subscribe(ctx, store.acct.Account); err != nil {
		t.Fatal(err)
	}
	first := store.acct.SubscriptionID
	if first == "" || store.acct.SubscriptionResource != d.channels[first] {
		t.Fatalf("subscription: %+v channels=%v", store.acct, d.channels)
	}
	if exp := store.acct.SubscriptionExpiresAt.Sub(now); exp < 6*24*time.Hour || exp > 7*24*time.Hour {
		t.Fatalf("expires in %v, want just under a week", exp)
	}

	// Not due: nothing. Near expiry: a new channel, and the old one stopped.
	if err := n.RenewSubscriptions(ctx); err != nil || store.acct.SubscriptionID != first {
		t.Fatalf("renew before due: err=%v id=%q", err, store.acct.SubscriptionID)
	}
	n.now = func() time.Time { return now.Add(6 * 24 * time.Hour) }
	if err := n.RenewSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}
	second := store.acct.SubscriptionID
	if second == first || len(d.stopped) != 1 || d.stopped[0] != first {
		t.Fatalf("replace: id=%q stopped=%v", second, d.stopped)
	}

	if err := n.Unsubscribe(ctx, store.acct.Account); err != nil || len(d.channels) != 0 {
		t.Fatalf("unsubscribe: err=%v channels=%v", err, d.channels)
	}
}

func TestFolderTrashedAndDeleted(t *testing.T) {
	cases := map[string]struct {
		remove    func(d *drive, folder string)
		state     provider.FolderState
		uploadErr error
	}{
		"trashed": {func(d *drive, f string) { d.files[f].trashed = true }, provider.FolderTrashed, provider.ErrFolderTrashed},
		"deleted": {func(d *drive, f string) { delete(d.files, f) }, provider.FolderGone, provider.ErrFolderGone},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			d := newDrive(t)
			c := d.client()
			ctx := context.Background()
			if _, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("aaa"), 3); err != nil {
				t.Fatal(err)
			}
			first, err := c.Delta(ctx, acct(), "")
			if err != nil {
				t.Fatal(err)
			}
			tc.remove(d, c.state(acct().ID).folder)

			// The state is read from the cursor, so it works after a restart.
			if state, err := d.client().FolderState(ctx, acct(), first.Cursor); err != nil || state != tc.state {
				t.Fatalf("FolderState = %v, %v; want %v", state, err, tc.state)
			}
			// Uploads neither go into the trash nor create a second folder.
			if _, err := c.Upload(ctx, acct(), "/b.jpg", strings.NewReader("bbb"), 3); !errors.Is(err, tc.uploadErr) {
				t.Fatalf("upload: err = %v, want %v", err, tc.uploadErr)
			}
		})
	}
	if !errors.Is(provider.ErrFolderGone, provider.ErrNeedsReauth) {
		t.Fatal("ErrFolderGone must be a kind of ErrNeedsReauth (it disconnects)")
	}
}

func TestFolderRestoredFromTrash(t *testing.T) {
	d := newDrive(t)
	c := d.client()
	ctx := context.Background()
	id, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("aaa"), 3)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := c.Delta(ctx, acct(), "")
	folder := d.files[id].parent
	d.files[folder].trashed = true
	d.files[folder].trashed = false // restored
	if state, err := c.FolderState(ctx, acct(), first.Cursor); err != nil || state != provider.FolderPresent {
		t.Fatalf("FolderState = %v, %v; want present", state, err)
	}
	if _, err := c.Upload(ctx, acct(), "/b.jpg", strings.NewReader("bbb"), 3); err != nil {
		t.Fatalf("upload after restore: %v", err)
	}
}

func TestReconnectAfterFolderDeletionStartsFresh(t *testing.T) {
	d := newDrive(t)
	c := d.client()
	ctx := context.Background()

	// After reconnecting the cursor is "" and there is no folder: the first
	// sync is empty and creates nothing; the next upload makes the folder.
	first, err := c.Delta(ctx, acct(), "")
	if err != nil || first.Cursor != "|t1" || len(first.Changes) != 0 {
		t.Fatalf("delta = %+v, err=%v", first, err)
	}
	for _, f := range d.files {
		if f.name == FolderName {
			t.Fatal("sync created a folder")
		}
	}
	if state, err := c.FolderState(ctx, acct(), first.Cursor); err != nil || state != provider.FolderPresent {
		t.Fatalf("FolderState with no folder yet = %v, %v; want present", state, err)
	}
	id, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("aaa"), 3)
	if err != nil {
		t.Fatal(err)
	}
	// The next sync picks up the new folder.
	next, err := c.Delta(ctx, acct(), first.Cursor)
	if err != nil || next.Cursor != d.files[id].parent+"|t2" {
		t.Fatalf("delta = %+v, err=%v", next, err)
	}
}

func TestParallelUploadsCreateOneFolder(t *testing.T) {
	d := newDrive(t)
	c := d.client()
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			if _, err := c.Upload(ctx, acct(), fmt.Sprintf("/%d.jpg", i), strings.NewReader("x"), 1); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	folders := 0
	for _, f := range d.files {
		if f.name == FolderName {
			folders++
		}
	}
	if folders != 1 {
		t.Fatalf("%d Petty folders, want 1", folders)
	}
}

func TestUserFolderOfTheSameNameIsNotAdopted(t *testing.T) {
	d := newDrive(t)
	d.files["mine"] = &file{id: "mine", name: FolderName, parent: "root", byUser: true}
	c := d.client()
	ctx := context.Background()
	if _, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("aaa"), 3); err != nil {
		t.Fatal(err)
	}
	for _, f := range d.files {
		if f.data != nil && f.parent == "mine" {
			t.Fatal("uploaded into the user's own Petty folder")
		}
	}
	if got := c.state(acct().ID).folder; got == "" || got == "mine" {
		t.Fatalf("folder = %q; want a folder the app created", got)
	}
}

// A folder made before the app was renamed is renamed and kept, so its photos
// stay in the library instead of a second folder being created.
func TestLegacyFolderIsRenamed(t *testing.T) {
	d := newDrive(t)
	d.files["old"] = &file{id: "old", name: legacyFolderName, parent: "root"}
	c := d.client()
	id, err := c.Upload(context.Background(), acct(), "/a.jpg", strings.NewReader("aaa"), 3)
	if err != nil {
		t.Fatal(err)
	}
	if d.files[id].parent != "old" || d.files["old"].name != FolderName {
		t.Fatalf("uploaded into %q; legacy folder now named %q", d.files[id].parent, d.files["old"].name)
	}
	folders := 0
	for _, f := range d.files {
		if f.data == nil {
			folders++
		}
	}
	if folders != 1 {
		t.Fatalf("%d folders, want the renamed one only", folders)
	}
}
