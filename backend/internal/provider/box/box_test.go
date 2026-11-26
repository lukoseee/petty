package box

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"petty/internal/config"
	"petty/internal/provider"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

type item struct {
	id, name, parent, typ string
	data                  []byte
	status                string // "active", "trashed" or "deleted"
}

type event struct{ typ, id string }

// boxAPI is a minimal stand-in for Box's OAuth, content, upload and webhook
// endpoints.
type boxAPI struct {
	t   *testing.T
	srv *httptest.Server
	dl  *httptest.Server // the download host links redirect to

	mu       sync.Mutex
	items    map[string]*item
	seq      int
	refresh  string // the one valid refresh token
	refreshN int
	space    int64
	events   []event // returned for stream position 100
	sessions map[string]*session
	hooks    map[string]webhook
	dlAuth   string // Authorization header seen on the download host
	commits  int
	revoked  []string
}

type session struct {
	folder, name string
	size         int64
	data         []byte
}

func newBoxAPI(t *testing.T) *boxAPI {
	b := &boxAPI{t: t, items: map[string]*item{}, refresh: "r1", space: 1 << 30, sessions: map[string]*session{}, hooks: map[string]webhook{}}
	b.srv = httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(b.srv.Close)
	b.dl = httptest.NewServer(http.HandlerFunc(b.download))
	t.Cleanup(b.dl.Close)
	return b
}

func (b *boxAPI) newID() string {
	b.seq++
	return strconv.Itoa(1000 + b.seq)
}

func (b *boxAPI) used() int64 {
	var n int64
	for _, it := range b.items {
		n += int64(len(it.data))
	}
	return n
}

func (b *boxAPI) add(it *item) *item {
	if it.status == "" {
		it.status = "active"
	}
	if it.typ == "" {
		it.typ = "file"
	}
	b.items[it.id] = it
	return it
}

func (b *boxAPI) folder() *item {
	for _, it := range b.items {
		if it.typ == "folder" && it.name == FolderName && it.parent == "0" && it.status == "active" {
			return it
		}
	}
	return nil
}

func boxErr(w http.ResponseWriter, status int, code string, conflicts any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body := map[string]any{"type": "error", "status": status, "code": code, "message": code}
	if conflicts != nil {
		body["context_info"] = map[string]any{"conflicts": conflicts}
	}
	_ = json.NewEncoder(w).Encode(body)
}

func fileJSON(it *item) map[string]any {
	return map[string]any{"type": it.typ, "id": it.id, "name": it.name, "size": len(it.data), "item_status": it.status, "parent": map[string]string{"id": it.parent}}
}

func (b *boxAPI) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/2.0/folders/0/items" {
		time.Sleep(20 * time.Millisecond) // widen the window for concurrent folder lookups
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	p, q := r.URL.Path, r.URL.Query()

	switch p {
	case "/oauth2/token":
		_ = r.ParseForm()
		switch {
		case r.Form.Get("grant_type") == "authorization_code" && r.Form.Get("code") == "code":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "a", "expires_in": 3600, "refresh_token": b.refresh})
		case r.Form.Get("grant_type") == "refresh_token" && r.Form.Get("refresh_token") == b.refresh:
			b.refreshN++
			b.refresh = fmt.Sprintf("r%d", b.refreshN+1) // single use: the old one stops working
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "a", "expires_in": 3600, "refresh_token": b.refresh})
		default:
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "Invalid refresh token"})
		}
		return
	case "/oauth2/revoke":
		_ = r.ParseForm()
		b.revoked = append(b.revoked, r.Form.Get("token"))
		return
	}
	if r.Header.Get("Authorization") != "Bearer a" {
		w.WriteHeader(401)
		return
	}

	switch {
	case p == "/2.0/users/me":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "u-1", "name": "Ada", "login": "ada@example.com", "space_amount": b.space, "space_used": b.used()})

	case p == "/2.0/folders" && r.Method == http.MethodPost:
		var in struct {
			Name   string `json:"name"`
			Parent struct {
				ID string `json:"id"`
			} `json:"parent"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if f := b.folder(); f != nil && f.status == "active" {
			boxErr(w, 409, "item_name_in_use", []any{map[string]string{"type": "folder", "id": f.id}})
			return
		}
		it := b.add(&item{id: b.newID(), name: in.Name, parent: in.Parent.ID, typ: "folder"})
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(map[string]string{"id": it.id})

	case strings.HasPrefix(p, "/2.0/folders/") && strings.HasSuffix(p, "/items"):
		parent := strings.TrimSuffix(strings.TrimPrefix(p, "/2.0/folders/"), "/items")
		var out []any
		for _, it := range b.items {
			if it.parent == parent && it.status == "active" {
				out = append(out, fileJSON(it))
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"entries": out})

	case strings.HasPrefix(p, "/2.0/folders/") && strings.HasSuffix(p, "/trash"):
		it := b.items[strings.TrimSuffix(strings.TrimPrefix(p, "/2.0/folders/"), "/trash")]
		if it == nil || it.status != "trashed" {
			boxErr(w, 404, "not_found", nil)
			return
		}
		_ = json.NewEncoder(w).Encode(fileJSON(it))

	case strings.HasPrefix(p, "/2.0/folders/") && r.Method == http.MethodPut:
		it := b.items[strings.TrimPrefix(p, "/2.0/folders/")]
		var in struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if it == nil {
			boxErr(w, 404, "not_found", nil)
			return
		}
		it.name = in.Name
		_ = json.NewEncoder(w).Encode(fileJSON(it))

	case strings.HasPrefix(p, "/2.0/folders/"):
		it := b.items[strings.TrimPrefix(p, "/2.0/folders/")]
		if it == nil || it.status != "active" { // trashed folders are not found by a plain lookup
			boxErr(w, 404, "not_found", nil)
			return
		}
		_ = json.NewEncoder(w).Encode(fileJSON(it))

	case p == "/2.0/files/content" && r.Method == http.MethodPost:
		b.upload(w, r)

	case p == "/2.0/files/upload_sessions" && r.Method == http.MethodPost:
		var in struct {
			FolderID string `json:"folder_id"`
			FileSize int64  `json:"file_size"`
			FileName string `json:"file_name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if b.used()+in.FileSize > b.space {
			boxErr(w, 403, "storage_limit_exceeded", nil)
			return
		}
		id := b.newID()
		b.sessions[id] = &session{folder: in.FolderID, name: in.FileName, size: in.FileSize}
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "part_size": 4, "total_parts": (in.FileSize + 3) / 4})

	case strings.HasPrefix(p, "/2.0/files/upload_sessions/") && strings.HasSuffix(p, "/commit"):
		s := b.sessions[strings.TrimSuffix(strings.TrimPrefix(p, "/2.0/files/upload_sessions/"), "/commit")]
		sum := sha1.Sum(s.data)
		if r.Header.Get("Digest") != "sha="+base64.StdEncoding.EncodeToString(sum[:]) || int64(len(s.data)) != s.size {
			boxErr(w, 412, "precondition_failed", nil)
			return
		}
		b.commits++
		if b.commits == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(202) // still assembling
			return
		}
		it := b.add(&item{id: b.newID(), name: s.name, parent: s.folder, data: s.data})
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(map[string]any{"entries": []any{fileJSON(it)}})

	case strings.HasPrefix(p, "/2.0/files/upload_sessions/") && r.Method == http.MethodPut:
		s := b.sessions[strings.TrimPrefix(p, "/2.0/files/upload_sessions/")]
		data, _ := io.ReadAll(r.Body)
		sum := sha1.Sum(data)
		want := fmt.Sprintf("bytes %d-%d/%d", len(s.data), len(s.data)+len(data)-1, s.size)
		if r.Header.Get("Content-Range") != want || r.Header.Get("Digest") != "sha="+base64.StdEncoding.EncodeToString(sum[:]) {
			boxErr(w, 416, "range_not_satisfiable", nil)
			return
		}
		s.data = append(s.data, data...)
		_ = json.NewEncoder(w).Encode(map[string]any{"part": map[string]any{"offset": len(s.data) - len(data), "size": len(data)}})

	case strings.HasPrefix(p, "/2.0/files/upload_sessions/") && r.Method == http.MethodDelete:
		delete(b.sessions, strings.TrimPrefix(p, "/2.0/files/upload_sessions/"))
		w.WriteHeader(204)

	case strings.HasPrefix(p, "/2.0/files/") && strings.HasSuffix(p, "/content"):
		it := b.items[strings.TrimSuffix(strings.TrimPrefix(p, "/2.0/files/"), "/content")]
		if it == nil || it.status != "active" {
			boxErr(w, 404, "not_found", nil)
			return
		}
		// A different host, as dl.boxcloud.com is.
		http.Redirect(w, r, strings.Replace(b.dl.URL, "127.0.0.1", "localhost", 1)+"/dl/"+it.id, http.StatusFound)

	case strings.HasPrefix(p, "/2.0/files/"):
		it := b.items[strings.TrimPrefix(p, "/2.0/files/")]
		if it == nil || it.status == "deleted" {
			boxErr(w, 404, "not_found", nil)
			return
		}
		if r.Method == http.MethodDelete {
			it.status = "trashed"
			w.WriteHeader(204)
			return
		}
		_ = json.NewEncoder(w).Encode(fileJSON(it))

	case p == "/2.0/events":
		switch q.Get("stream_position") {
		case "now":
			_ = json.NewEncoder(w).Encode(map[string]any{"entries": []any{}, "next_stream_position": 100})
		case "100":
			var out []any
			for _, e := range b.events {
				out = append(out, map[string]any{"event_type": "ITEM_UPLOAD", "source": map[string]string{"type": e.typ, "id": e.id}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"chunk_size": len(out), "entries": out, "next_stream_position": 101})
		case "101":
			_ = json.NewEncoder(w).Encode(map[string]any{"chunk_size": 0, "entries": []any{}, "next_stream_position": 101})
		default:
			boxErr(w, 400, "invalid_stream_position", nil)
		}

	case p == "/2.0/webhooks" && r.Method == http.MethodPost:
		var in struct {
			Target struct {
				ID   string `json:"id"`
				Type string `json:"type"`
			} `json:"target"`
			Address  string   `json:"address"`
			Triggers []string `json:"triggers"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if b.items[in.Target.ID] == nil || in.Target.ID == "0" {
			boxErr(w, 404, "not_found", nil)
			return
		}
		for _, h := range b.hooks {
			if h.Target.ID == in.Target.ID {
				boxErr(w, 409, "conflict", nil)
				return
			}
		}
		var h webhook
		h.ID, h.Address, h.Target.ID, h.Target.Type = b.newID(), in.Address, in.Target.ID, in.Target.Type
		b.hooks[h.ID] = h
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(h)

	case p == "/2.0/webhooks":
		var out []webhook
		for _, h := range b.hooks {
			out = append(out, h)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"entries": out})

	case strings.HasPrefix(p, "/2.0/webhooks/"):
		id := strings.TrimPrefix(p, "/2.0/webhooks/")
		h, ok := b.hooks[id]
		if !ok {
			boxErr(w, 404, "not_found", nil)
			return
		}
		if r.Method == http.MethodDelete {
			delete(b.hooks, id)
			w.WriteHeader(204)
			return
		}
		_ = json.NewEncoder(w).Encode(h)

	default:
		b.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(500)
	}
}

func (b *boxAPI) download(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dlAuth = r.Header.Get("Authorization")
	it := b.items[strings.TrimPrefix(r.URL.Path, "/dl/")]
	http.ServeContent(w, r, it.name, time.Time{}, bytes.NewReader(it.data))
}

// upload handles a single-request upload, checking the attributes part comes
// before the file.
func (b *boxAPI) upload(w http.ResponseWriter, r *http.Request) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		boxErr(w, 400, "bad_request", nil)
		return
	}
	mr := multipart.NewReader(r.Body, params["boundary"])
	first, err := mr.NextPart()
	if err != nil || first.FormName() != "attributes" {
		boxErr(w, 400, "metadata_after_file_contents", nil)
		return
	}
	var attrs struct {
		Name   string `json:"name"`
		Parent struct {
			ID string `json:"id"`
		} `json:"parent"`
	}
	_ = json.NewDecoder(first).Decode(&attrs)
	file, err := mr.NextPart()
	if err != nil || file.FormName() != "file" {
		boxErr(w, 400, "bad_request", nil)
		return
	}
	data, _ := io.ReadAll(file)
	if b.items[attrs.Parent.ID] == nil || b.items[attrs.Parent.ID].status != "active" {
		boxErr(w, 404, "not_found", nil)
		return
	}
	for _, it := range b.items {
		if it.parent == attrs.Parent.ID && it.name == attrs.Name && it.status == "active" {
			boxErr(w, 409, "item_name_in_use", map[string]string{"type": "file", "id": it.id})
			return
		}
	}
	if b.used()+int64(len(data)) > b.space {
		boxErr(w, 403, "storage_limit_exceeded", nil)
		return
	}
	it := b.add(&item{id: b.newID(), name: attrs.Name, parent: attrs.Parent.ID, data: data})
	w.WriteHeader(201)
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "entries": []any{fileJSON(it)}})
}

// tokenStore records saved refresh tokens; failNext fails that many saves.
type tokenStore struct {
	mu       sync.Mutex
	saved    []string
	failNext int
}

func (s *tokenStore) SaveRefreshToken(_ context.Context, _ uuid.UUID, token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failNext > 0 {
		s.failNext--
		return errors.New("database down")
	}
	s.saved = append(s.saved, token)
	return nil
}

func (b *boxAPI) client(tokens provider.TokenStore) *Client {
	c := New(config.OAuthApp{ClientID: "id", ClientSecret: "secret", RedirectURI: "http://localhost/cb"}, tokens)
	c.authURL = b.srv.URL + "/authorize"
	c.apiURL = b.srv.URL
	c.uploadURL = b.srv.URL
	return c
}

var testAccountID = uuid.MustParse("00000000-0000-0000-0000-0000000000b0")

func acct() provider.Account {
	return provider.Account{ID: testAccountID, Provider: Name, RefreshToken: "r1"}
}

func TestAuthorizeURLAndExchange(t *testing.T) {
	b := newBoxAPI(t)
	c := b.client(&tokenStore{})
	u, _ := url.Parse(c.AuthorizeURL("st", "chal"))
	q := u.Query()
	if q.Get("client_id") != "id" || q.Get("response_type") != "code" || q.Get("state") != "st" || q.Has("code_challenge") {
		t.Fatalf("authorize URL: %s", u)
	}
	res, err := c.Exchange(context.Background(), "code", "verifier")
	if err != nil {
		t.Fatal(err)
	}
	if res.ExternalAccountID != "u-1" || res.DisplayName != "Ada (ada@example.com)" || res.RefreshToken != "r1" {
		t.Fatalf("link result: %+v", res)
	}
}

func TestRefreshTokenRotationIsSaved(t *testing.T) {
	b := newBoxAPI(t)
	store := &tokenStore{failNext: 1}
	c := b.client(store)
	ctx := context.Background()

	// The first refresh's token cannot be saved: the call fails, but the new
	// token is kept (the old one no longer works) and saved on the next call.
	if _, _, err := c.Quota(ctx, acct()); err == nil {
		t.Fatal("want the failed save reported")
	}
	if _, _, err := c.Quota(ctx, acct()); err != nil {
		t.Fatal(err)
	}
	if len(store.saved) != 1 || store.saved[0] != "r2" || b.refresh != "r2" {
		t.Fatalf("saved = %v, valid = %s", store.saved, b.refresh)
	}

	// Revoked (or expired) on Box's side: reconnect.
	b.mu.Lock()
	b.refresh = "other"
	b.mu.Unlock()
	c.forgetAccess(testAccountID)
	if _, _, err := c.Quota(ctx, acct()); !errors.Is(err, provider.ErrNeedsReauth) {
		t.Fatalf("err = %v, want ErrNeedsReauth", err)
	}
}

func TestUploadIntoFolderAndIdempotency(t *testing.T) {
	b := newBoxAPI(t)
	c := b.client(&tokenStore{})
	ctx := context.Background()
	id, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("aaa"), 3)
	if err != nil {
		t.Fatal(err)
	}
	f := b.folder()
	if f == nil || b.items[id].parent != f.id || string(b.items[id].data) != "aaa" {
		t.Fatalf("uploaded %+v into %+v", b.items[id], f)
	}
	// Same name and size: the earlier upload is reused.
	again, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("aaa"), 3)
	if err != nil || again != id {
		t.Fatalf("re-upload = %s, %v; want %s", again, err, id)
	}
	// Different size: replaced.
	replaced, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("aaaa"), 4)
	if err != nil || replaced == id || b.items[id].status != "trashed" || string(b.items[replaced].data) != "aaaa" {
		t.Fatalf("replace = %s, %v", replaced, err)
	}
}

func TestExistingFolderIsUsed(t *testing.T) {
	b := newBoxAPI(t)
	b.add(&item{id: "mine", name: FolderName, parent: "0", typ: "folder"})
	c := b.client(&tokenStore{})
	id, err := c.Upload(context.Background(), acct(), "/a.jpg", strings.NewReader("aaa"), 3)
	if err != nil || b.items[id].parent != "mine" {
		t.Fatalf("upload = %s, %v", id, err)
	}
}

func TestChunkedUpload(t *testing.T) {
	b := newBoxAPI(t)
	c := b.client(&tokenStore{})
	c.singleUploadLimit = 4
	data := "0123456789" // parts of 4, 4 and 2 bytes
	id, err := c.Upload(context.Background(), acct(), "/big.mp4", strings.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if string(b.items[id].data) != data || b.commits != 2 {
		t.Fatalf("stored %q after %d commits", b.items[id].data, b.commits)
	}
}

func TestUploadFullAccountIsInsufficientSpace(t *testing.T) {
	b := newBoxAPI(t)
	b.space = 2
	c := b.client(&tokenStore{})
	ctx := context.Background()
	if _, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("aaa"), 3); !errors.Is(err, provider.ErrInsufficientSpace) {
		t.Fatalf("single: err = %v", err)
	}
	c.singleUploadLimit = 1
	if _, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("aaa"), 3); !errors.Is(err, provider.ErrInsufficientSpace) {
		t.Fatalf("session: err = %v", err)
	}
}

func TestLinksDownloadDeleteAndQuota(t *testing.T) {
	b := newBoxAPI(t)
	c := b.client(&tokenStore{})
	ctx := context.Background()
	id, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("abcdef"), 6)
	if err != nil {
		t.Fatal(err)
	}

	link, expires, err := c.TemporaryURL(ctx, acct(), id)
	if err != nil || !strings.HasSuffix(link, "/dl/"+id) || !expires.After(time.Now()) {
		t.Fatalf("link = %s, %v, %v", link, expires, err)
	}

	content, err := c.DownloadRange(ctx, acct(), id, "bytes=1-2")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(content.Body)
	_ = content.Body.Close()
	if content.Status != 206 || string(got) != "bc" || content.ContentRange != "bytes 1-2/6" {
		t.Fatalf("range: %d %q %q", content.Status, got, content.ContentRange)
	}
	if b.dlAuth != "" {
		t.Fatal("access token sent to the download host")
	}

	used, total, err := c.Quota(ctx, acct())
	if err != nil || used != 6 || total != 1<<30 {
		t.Fatalf("quota = %d/%d, %v", used, total, err)
	}

	if err := c.Delete(ctx, acct(), id); err != nil || b.items[id].status != "trashed" {
		t.Fatalf("delete: %v", err)
	}
	if err := c.Delete(ctx, acct(), "missing"); err != nil {
		t.Fatalf("delete missing: %v", err)
	}
	if _, _, err := c.TemporaryURL(ctx, acct(), id); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("link to trashed file: %v", err)
	}
}

func TestDelta(t *testing.T) {
	b := newBoxAPI(t)
	c := b.client(&tokenStore{})
	ctx := context.Background()
	if _, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("aaa"), 3); err != nil {
		t.Fatal(err)
	}
	folder := b.folder().id

	first, err := c.Delta(ctx, acct(), "")
	if err != nil {
		t.Fatal(err)
	}
	if first.Cursor != folder+"|100" || len(first.Changes) != 1 || first.Changes[0].Path != "/a.jpg" || first.Changes[0].Size != 3 {
		t.Fatalf("initial delta = %+v", first)
	}

	b.add(&item{id: "in", name: "new.jpg", parent: folder, data: []byte("nnnnn")})          // added in Box
	b.add(&item{id: "out", name: "x.jpg", parent: "0", data: []byte("x")})                  // moved out
	b.add(&item{id: "binned", name: "y.jpg", parent: folder, status: "trashed"})            // trashed
	b.add(&item{id: "sub", name: "Sub", parent: folder, typ: "folder"})                     // a folder: ignored
	b.events = []event{{"file", "in"}, {"file", "out"}, {"file", "in"}, {"file", "binned"}, // "in" twice: once
		{"file", "gone"}, {"folder", "sub"}}

	next, err := c.Delta(ctx, acct(), first.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Change{
		{Path: "/new.jpg", RemoteID: "in", Size: 5},
		{RemoteID: "out", Deleted: true},
		{RemoteID: "binned", Deleted: true},
		{RemoteID: "gone", Deleted: true},
	}
	if next.Cursor != folder+"|101" || !next.HasMore || len(next.Changes) != len(want) {
		t.Fatalf("delta = %+v", next)
	}
	for i := range want {
		if next.Changes[i] != want[i] {
			t.Fatalf("change %d = %+v, want %+v", i, next.Changes[i], want[i])
		}
	}
	last, err := c.Delta(ctx, acct(), next.Cursor)
	if err != nil || last.HasMore || len(last.Changes) != 0 || last.Cursor != next.Cursor {
		t.Fatalf("caught up: %+v, %v", last, err)
	}

	if _, err := c.Delta(ctx, acct(), folder+"|bad"); !errors.Is(err, provider.ErrCursorReset) {
		t.Fatalf("invalid position: err = %v, want ErrCursorReset", err)
	}
	if _, err := c.Delta(ctx, acct(), "100"); !errors.Is(err, provider.ErrCursorReset) {
		t.Fatalf("malformed cursor: err = %v, want ErrCursorReset", err)
	}
}

func TestFolderTrashedRestoredAndDeleted(t *testing.T) {
	b := newBoxAPI(t)
	c := b.client(&tokenStore{})
	ctx := context.Background()
	d, err := c.Delta(ctx, acct(), "") // creates the folder
	if err != nil {
		t.Fatal(err)
	}
	f := b.folder()
	state := func() provider.FolderState {
		t.Helper()
		s, err := c.FolderState(ctx, acct(), d.Cursor)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if state() != provider.FolderPresent {
		t.Fatal("new folder not present")
	}

	f.status = "trashed"
	if state() != provider.FolderTrashed {
		t.Fatal("trashed folder not reported")
	}
	if _, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("aaa"), 3); !errors.Is(err, provider.ErrFolderTrashed) {
		t.Fatalf("upload while trashed: %v", err)
	}

	f.status = "active"
	if state() != provider.FolderPresent {
		t.Fatal("restored folder not present")
	}

	f.status = "deleted"
	if state() != provider.FolderGone {
		t.Fatal("deleted folder not gone")
	}
	if _, err := c.Upload(ctx, acct(), "/a.jpg", strings.NewReader("aaa"), 3); err != nil {
		t.Fatalf("upload after reconnecting: %v", err) // a new folder
	}
	if nf := b.folder(); nf == nil || nf.id == f.id {
		t.Fatal("no new folder after the old one was deleted")
	}
	if s, err := c.FolderState(ctx, acct(), ""); err != nil || s != provider.FolderPresent {
		t.Fatalf("no cursor yet: %v, %v", s, err)
	}
}

// Box refuses a second folder of the same name (409), so concurrent first
// uploads must all end up in the one folder that won.
func TestParallelUploadsShareOneFolder(t *testing.T) {
	b := newBoxAPI(t)
	c := b.client(&tokenStore{})
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			name := fmt.Sprintf("/%d.jpg", i)
			if _, err := c.Upload(context.Background(), acct(), name, strings.NewReader("aaa"), 3); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	folder := b.folder()
	for _, it := range b.items {
		if it.typ == "folder" && it != folder {
			t.Fatalf("second folder %+v", it)
		}
		if it.typ == "file" && it.parent != folder.id {
			t.Fatalf("file %s outside the folder", it.name)
		}
	}
}

func TestRevokeUsesNewestToken(t *testing.T) {
	b := newBoxAPI(t)
	c := b.client(&tokenStore{})
	ctx := context.Background()
	if _, _, err := c.Quota(ctx, acct()); err != nil { // rotates r1 → r2
		t.Fatal(err)
	}
	if err := c.Revoke(ctx, acct()); err != nil {
		t.Fatal(err)
	}
	if len(b.revoked) != 1 || b.revoked[0] != "r2" {
		t.Fatalf("revoked %v", b.revoked)
	}
}

// A folder made before the app was renamed is renamed and kept, so its photos
// stay in the library instead of a second folder being created.
func TestLegacyFolderIsRenamed(t *testing.T) {
	b := newBoxAPI(t)
	b.add(&item{id: "old", name: legacyFolderName, parent: "0", typ: "folder"})
	c := b.client(&tokenStore{})
	id, err := c.Upload(context.Background(), acct(), "/a.jpg", strings.NewReader("aaa"), 3)
	if err != nil {
		t.Fatal(err)
	}
	if b.items[id].parent != "old" || b.items["old"].name != FolderName {
		t.Fatalf("uploaded into %q; legacy folder now named %q", b.items[id].parent, b.items["old"].name)
	}
	folders := 0
	for _, it := range b.items {
		if it.typ == "folder" {
			folders++
		}
	}
	if folders != 1 {
		t.Fatalf("%d folders, want the renamed one only", folders)
	}
}
