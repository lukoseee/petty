package onedrive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"unicloud/internal/config"
	"unicloud/internal/provider"
)

// graph is a minimal stand-in for the Microsoft endpoints the client uses.
type graph struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	refresh  string // the currently valid refresh token
	issued   int
	files    map[string][]byte // by name
	free     int64             // bytes left in the drive
	quota403 bool
	fragAuth bool // an upload fragment carried an Authorization header
}

func newGraph(t *testing.T) *graph {
	g := &graph{t: t, refresh: "r0", files: map[string][]byte{}, free: 1 << 20}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *graph) client(store provider.TokenStore) *Client {
	c := New(config.OAuthApp{ClientID: "id", ClientSecret: "secret", RedirectURI: "http://app/cb"}, store)
	c.loginURL, c.graphURL = g.srv.URL+"/login", g.srv.URL+"/graph"
	c.singleUploadLimit, c.chunkSize = 100, 320<<10
	return c
}

func writeErr(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": code}})
}

func (g *graph) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := r.URL.Path
	switch {
	case p == "/login/token":
		_ = r.ParseForm()
		if r.PostForm.Get("client_secret") != "secret" || r.PostForm.Get("refresh_token") != g.refresh {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"bad token"}`)
			return
		}
		g.issued++
		g.refresh = fmt.Sprintf("r%d", g.issued) // rotates on every refresh
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "a", "expires_in": 3600, "refresh_token": g.refresh})
		return
	case p == "/upload":
		g.fragment(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer a" {
		writeErr(w, 401, "InvalidAuthenticationToken")
		return
	}
	name, isItem := strings.CutPrefix(p, "/graph/me/drive/special/approot:/")
	switch {
	case p == "/graph/me/drive":
		if g.quota403 {
			writeErr(w, 403, "accessDenied")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"quota": map[string]any{"used": 10, "total": 100}})
	case isItem && r.Method == http.MethodGet:
		data, ok := g.files[strings.TrimSuffix(name, ":")]
		if !ok {
			writeErr(w, 404, "itemNotFound")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "id-" + name, "size": len(data), "file": map[string]any{}})
	case isItem && strings.HasSuffix(name, ":/content"):
		data, _ := io.ReadAll(r.Body)
		if int64(len(data)) > g.free {
			writeErr(w, 507, "quotaLimitReached")
			return
		}
		g.files[strings.TrimSuffix(name, ":/content")] = data
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "id-x", "size": len(data)})
	case isItem && strings.HasSuffix(name, ":/createUploadSession"):
		var req struct {
			Item struct {
				FileSize int64 `json:"fileSize"`
			} `json:"item"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Item.FileSize > g.free {
			writeErr(w, 507, "quotaLimitReached")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"uploadUrl": g.srv.URL + "/upload?name=" + strings.TrimSuffix(name, ":/createUploadSession")})
	case strings.HasPrefix(p, "/graph/me/drive/items/") && r.Method == http.MethodDelete:
		writeErr(w, 404, "itemNotFound")
	case strings.HasPrefix(p, "/graph/me/drive/items/"):
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "x", "@microsoft.graph.downloadUrl": "https://dl.example/x"})
	default:
		writeErr(w, 400, "invalidRequest")
	}
}

func (g *graph) fragment(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		g.fragAuth = true
	}
	name := r.URL.Query().Get("name")
	var start, end, total int64
	if _, err := fmt.Sscanf(r.Header.Get("Content-Range"), "bytes %d-%d/%d", &start, &end, &total); err != nil {
		writeErr(w, 400, "invalidRange")
		return
	}
	data, _ := io.ReadAll(r.Body)
	if int64(len(g.files[name])) != start || int64(len(data)) != end-start+1 {
		writeErr(w, 416, "invalidRange")
		return
	}
	g.files[name] = append(g.files[name], data...)
	if end+1 < total {
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{"nextExpectedRanges": []string{fmt.Sprintf("%d-", end+1)}})
		return
	}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"id": "id-big", "size": total})
}

// memStore records saved refresh tokens.
type memStore struct {
	mu    sync.Mutex
	saved []string
	err   error
}

func (s *memStore) SaveRefreshToken(_ context.Context, _ uuid.UUID, token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.saved = append(s.saved, token)
	return nil
}

func account(refresh string) provider.Account {
	return provider.Account{ID: uuid.MustParse("11111111-1111-1111-1111-111111111111"), Provider: Name, RefreshToken: refresh}
}

func TestRefreshSavesRotatedToken(t *testing.T) {
	g := newGraph(t)
	store := &memStore{}
	c := g.client(store)
	ctx := context.Background()

	if _, _, err := c.Quota(ctx, account("r0")); err != nil {
		t.Fatal(err)
	}
	if len(store.saved) != 1 || store.saved[0] != "r1" {
		t.Fatalf("saved = %v, want [r1]", store.saved)
	}

	// The caller still passes the token it loaded earlier; the client keeps
	// using the newest one, so a later refresh works even though r0 is gone.
	c.state(account("r0").ID).access = ""
	if _, _, err := c.Quota(ctx, account("r0")); err != nil {
		t.Fatalf("refresh with the rotated token: %v", err)
	}
	if len(store.saved) != 2 || store.saved[1] != "r2" {
		t.Fatalf("saved = %v, want [r1 r2]", store.saved)
	}
}

func TestRefreshNotUsedUntilSaved(t *testing.T) {
	g := newGraph(t)
	store := &memStore{err: errors.New("db down")}
	c := g.client(store)
	if _, _, err := c.Quota(context.Background(), account("r0")); err == nil || !strings.Contains(err.Error(), "save rotated refresh token") {
		t.Fatalf("err = %v, want a save error", err)
	}
	if c.state(account("r0").ID).access != "" {
		t.Fatal("access token cached although the new refresh token was not saved")
	}
}

func TestInvalidGrantNeedsReauth(t *testing.T) {
	g := newGraph(t)
	c := g.client(&memStore{})
	if _, _, err := c.Quota(context.Background(), account("revoked")); !errors.Is(err, provider.ErrNeedsReauth) {
		t.Fatalf("err = %v, want ErrNeedsReauth", err)
	}
}

func TestUploadFullDriveIsInsufficientSpace(t *testing.T) {
	g := newGraph(t)
	g.free = 10
	c := g.client(&memStore{})
	ctx := context.Background()

	// Single PUT: OneDrive answers 507 quotaLimitReached.
	if _, err := c.Upload(ctx, account("r0"), "/small.jpg", strings.NewReader(strings.Repeat("x", 50)), 50); !errors.Is(err, provider.ErrInsufficientSpace) {
		t.Fatalf("single upload: err = %v, want ErrInsufficientSpace", err)
	}
	// Upload session: refused when created, before any bytes are sent.
	big := strings.Repeat("x", 1000)
	if _, err := c.Upload(ctx, account("r0"), "/big.mp4", strings.NewReader(big), int64(len(big))); !errors.Is(err, provider.ErrInsufficientSpace) {
		t.Fatalf("session upload: err = %v, want ErrInsufficientSpace", err)
	}
	if len(g.files) != 0 {
		t.Fatalf("files stored: %v", g.files)
	}
}

func TestUploadSessionAndIdempotency(t *testing.T) {
	g := newGraph(t)
	c := g.client(&memStore{})
	c.chunkSize = 320 << 10
	ctx := context.Background()
	data := strings.Repeat("y", 800<<10) // three fragments
	g.free = 1 << 30

	id, err := c.Upload(ctx, account("r0"), "/clip.mp4", strings.NewReader(data), int64(len(data)))
	if err != nil || id != "id-big" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	if string(g.files["clip.mp4"]) != data {
		t.Fatal("uploaded bytes differ")
	}
	if g.fragAuth {
		t.Fatal("upload fragment sent an Authorization header")
	}
	// Same name and size again: the existing file is reused.
	id, err = c.Upload(ctx, account("r0"), "/clip.mp4", strings.NewReader(data), int64(len(data)))
	if err != nil || id != "id-clip.mp4:" {
		t.Fatalf("re-upload: id=%q err=%v", id, err)
	}
}

func TestQuotaDownloadAndDelete(t *testing.T) {
	g := newGraph(t)
	c := g.client(&memStore{})
	ctx := context.Background()

	if used, total, err := c.Quota(ctx, account("r0")); err != nil || used != 10 || total != 100 {
		t.Fatalf("quota = %d/%d err=%v", used, total, err)
	}
	g.quota403 = true
	if _, total, err := c.Quota(ctx, account("r0")); err != nil || total != 0 {
		t.Fatalf("quota without permission: total=%d err=%v, want unknown", total, err)
	}
	if u, _, err := c.TemporaryURL(ctx, account("r0"), "x"); err != nil || u != "https://dl.example/x" {
		t.Fatalf("download url=%q err=%v", u, err)
	}
	if err := c.Delete(ctx, account("r0"), "missing"); err != nil {
		t.Fatalf("delete missing: %v", err)
	}
}
