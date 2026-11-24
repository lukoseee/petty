package onedrive

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"unicloud/internal/changes"
	"unicloud/internal/config"
	"unicloud/internal/provider"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// subGraph stands in for the Graph endpoints used by subscriptions, delta and
// downloads.
type subGraph struct {
	srv *httptest.Server

	mu       sync.Mutex
	subs     map[string]subscription // by id
	seq      int
	failNext map[string]int // method -> status to answer once
	calls    []string
	root     string // app folder: "" (present) or "gone"
}

func newSubGraph(t *testing.T) *subGraph {
	g := &subGraph{subs: map[string]subscription{}, failNext: map[string]int{}}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *subGraph) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, r.Method+" "+r.URL.Path)
	p := strings.TrimPrefix(r.URL.Path, "/graph")
	if status := g.failNext[r.Method+" "+p]; status != 0 {
		delete(g.failNext, r.Method+" "+p)
		writeErr(w, status, "x")
		return
	}
	switch {
	case p == "/subscriptions" && r.Method == http.MethodPost:
		var s subscription
		_ = json.NewDecoder(r.Body).Decode(&s)
		g.seq++
		s.ID = "sub-" + string(rune('0'+g.seq))
		g.subs[s.ID] = s
		_ = json.NewEncoder(w).Encode(s)
	case p == "/subscriptions" && r.Method == http.MethodGet:
		var list []subscription
		for _, s := range g.subs {
			list = append(list, s)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": list})
	case strings.HasPrefix(p, "/subscriptions/") && r.Method == http.MethodPatch:
		id := strings.TrimPrefix(p, "/subscriptions/")
		s, ok := g.subs[id]
		if !ok {
			writeErr(w, 404, "itemNotFound")
			return
		}
		var upd subscription
		_ = json.NewDecoder(r.Body).Decode(&upd)
		s.Expires = upd.Expires
		g.subs[id] = s
		_ = json.NewEncoder(w).Encode(s)
	case strings.HasPrefix(p, "/subscriptions/") && r.Method == http.MethodDelete:
		delete(g.subs, strings.TrimPrefix(p, "/subscriptions/"))
		w.WriteHeader(http.StatusNoContent)
	case p == "/me/drive/special/approot":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "approot"})
	case p == "/me/drive/root/delta" && r.URL.Query().Get("token") == "latest":
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{}, "@odata.deltaLink": g.srv.URL + "/graph/me/drive/root/delta?token=t1"})
	case p == "/me/drive/root/delta" && r.URL.Query().Get("token") == "t1":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"value": []any{
				map[string]any{"id": "new", "name": "new.jpg", "size": 5, "file": map[string]any{}, "parentReference": map[string]any{"id": "approot"}},
				map[string]any{"id": "elsewhere", "name": "other.jpg", "size": 5, "file": map[string]any{}, "parentReference": map[string]any{"id": "documents"}},
				map[string]any{"id": "folder", "name": "Trip", "folder": map[string]any{}, "parentReference": map[string]any{"id": "approot"}},
				map[string]any{"id": "gone", "name": "old.jpg", "deleted": map[string]any{}},
			},
			"@odata.deltaLink": g.srv.URL + "/graph/me/drive/root/delta?token=t2",
		})
	case p == "/me/drive/items/approot":
		switch {
		case g.root == "":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "approot"})
		default:
			writeErr(w, 404, "itemNotFound")
		}
	case p == "/me/drive/root/delta" && r.URL.Query().Get("token") == "stale":
		writeErr(w, http.StatusGone, "resyncRequired")
	case p == "/me/drive/items/approot/children":
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{
			map[string]any{"id": "a", "name": "a.jpg", "size": 3, "file": map[string]any{}},
			map[string]any{"id": "sub", "name": "Sub", "folder": map[string]any{}},
		}})
	case p == "/me/drive/items/a/content":
		http.Redirect(w, r, g.srv.URL+"/download/a", http.StatusFound)
	case p == "/download/a":
		_, _ = io.WriteString(w, "abc")
	default:
		writeErr(w, 400, "invalidRequest")
	}
}

// subClient returns a client pointed at g with a valid access token cached,
// so no token endpoint is needed.
func (g *subGraph) subClient(acct provider.Account) *Client {
	c := New(config.OAuthApp{ClientID: "id", ClientSecret: "secret"}, &memStore{})
	c.graphURL = g.srv.URL + "/graph"
	s := c.state(acct.ID)
	s.refresh, s.seen, s.access, s.accessUntil = acct.RefreshToken, acct.RefreshToken, "a", time.Now().Add(time.Hour)
	return c
}

// subStore is a SubscriptionStore holding one account.
type subStore struct {
	mu   sync.Mutex
	acct provider.LinkedAccount
}

func (s *subStore) Get(_ context.Context, id uuid.UUID) (provider.LinkedAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != s.acct.ID {
		return provider.LinkedAccount{}, provider.ErrNotLinked
	}
	return s.acct, nil
}

func (s *subStore) List(context.Context) ([]provider.LinkedAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return []provider.LinkedAccount{s.acct}, nil
}

func (s *subStore) SaveSubscription(_ context.Context, _ uuid.UUID, id string, expires time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.acct.SubscriptionID, s.acct.SubscriptionExpiresAt = id, expires
	return nil
}

func (s *subStore) FindBySubscription(_ context.Context, providerName, id string) (uuid.UUID, error) {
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

func linked() provider.LinkedAccount {
	return provider.LinkedAccount{Account: account("r0"), Status: provider.StatusActive}
}

const testNotifyURL = "https://example.test/webhooks/onedrive"

func newTestNotifier(t *testing.T) (*Notifier, *subGraph, *subStore, *recorder) {
	g := newSubGraph(t)
	store := &subStore{acct: linked()}
	rec := &recorder{}
	n := NewNotifier(discard, g.subClient(store.acct.Account), store, rec, testNotifyURL, "secret-state")
	return n, g, store, rec
}

func TestValidationTokenIsEchoed(t *testing.T) {
	n, _, _, _ := newTestNotifier(t)
	r := chi.NewRouter()
	n.RegisterRoutes(r)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, WebhookPath+"?validationToken=a%2Bb%20c%3Cd%3E", nil))
	if w.Code != 200 || w.Body.String() != "a+b c<d>" || w.Header().Get("Content-Type") != "text/plain" {
		t.Fatalf("validation: %d %q %q", w.Code, w.Body.String(), w.Header().Get("Content-Type"))
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing nosniff")
	}
}

func TestNotificationsDispatchOnlyWithClientState(t *testing.T) {
	n, _, store, rec := newTestNotifier(t)
	store.acct.SubscriptionID = "sub-1"
	r := chi.NewRouter()
	n.RegisterRoutes(r)
	body := `{"value":[
		{"subscriptionId":"sub-1","clientState":"secret-state"},
		{"subscriptionId":"sub-1","clientState":"forged"},
		{"subscriptionId":"unknown","clientState":"secret-state"}]}`
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, WebhookPath, strings.NewReader(body)))
	if w.Code != http.StatusAccepted {
		t.Fatalf("status %d, want 202", w.Code)
	}
	want := changes.AccountChanged{Provider: Name, ProviderAccountID: store.acct.ID}
	if len(rec.events) != 1 || rec.events[0] != want {
		t.Fatalf("events = %+v, want [%+v]", rec.events, want)
	}
}

func TestSubscribeCreatesAndRenewals(t *testing.T) {
	n, g, store, _ := newTestNotifier(t)
	ctx := context.Background()
	now := time.Now()
	n.now = func() time.Time { return now }

	if err := n.Subscribe(ctx, store.acct.Account); err != nil {
		t.Fatal(err)
	}
	first := store.acct.SubscriptionID
	created := g.subs[first]
	if first == "" || created.Resource != "/me/drive/root" || created.NotificationURL != testNotifyURL {
		t.Fatalf("subscription = %+v", created)
	}
	if d := store.acct.SubscriptionExpiresAt.Sub(now); d < 28*24*time.Hour || d > 30*24*time.Hour {
		t.Fatalf("expires in %v, want just under 30 days", d)
	}

	// Not due yet: no calls. Close to expiry: renewed in place.
	g.calls = nil
	if err := n.RenewSubscriptions(ctx); err != nil || len(g.calls) != 0 {
		t.Fatalf("renew before due: err=%v calls=%v", err, g.calls)
	}
	n.now = func() time.Time { return now.Add(27 * 24 * time.Hour) }
	if err := n.RenewSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}
	if store.acct.SubscriptionID != first || len(g.calls) != 1 || !strings.HasPrefix(g.calls[0], "PATCH") {
		t.Fatalf("renewal: id=%q calls=%v", store.acct.SubscriptionID, g.calls)
	}

	// Gone at Microsoft (404 on renew): a new one is created.
	delete(g.subs, first)
	store.acct.SubscriptionExpiresAt = time.Time{}
	if err := n.RenewSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}
	if store.acct.SubscriptionID == "" || store.acct.SubscriptionID == first {
		t.Fatalf("after 404: id=%q, want a new subscription", store.acct.SubscriptionID)
	}
}

func TestSubscribeAdoptsExistingOnConflict(t *testing.T) {
	n, g, store, _ := newTestNotifier(t)
	ctx := context.Background()
	g.subs["existing"] = subscription{ID: "existing", Resource: "/me/drive/root", NotificationURL: testNotifyURL}
	g.failNext["POST /subscriptions"] = http.StatusConflict
	if err := n.Subscribe(ctx, store.acct.Account); err != nil {
		t.Fatal(err)
	}
	if store.acct.SubscriptionID != "existing" {
		t.Fatalf("id = %q, want the existing subscription", store.acct.SubscriptionID)
	}
}

func TestUnsubscribeDeletesSubscription(t *testing.T) {
	n, g, store, _ := newTestNotifier(t)
	ctx := context.Background()
	if err := n.Subscribe(ctx, store.acct.Account); err != nil {
		t.Fatal(err)
	}
	if err := n.Unsubscribe(ctx, store.acct.Account); err != nil {
		t.Fatal(err)
	}
	if len(g.subs) != 0 {
		t.Fatalf("subscriptions left: %v", g.subs)
	}
}

func TestNoPublicURLMeansNoSubscriptions(t *testing.T) {
	g := newSubGraph(t)
	store := &subStore{acct: linked()}
	n := NewNotifier(discard, g.subClient(store.acct.Account), store, &recorder{}, "", "s")
	if err := n.Subscribe(context.Background(), store.acct.Account); err != nil {
		t.Fatal(err)
	}
	if err := n.RenewSubscriptions(context.Background()); err != nil || len(g.calls) != 0 {
		t.Fatalf("err=%v calls=%v; want nothing", err, g.calls)
	}
}

func TestDeltaAppFolderOnly(t *testing.T) {
	g := newSubGraph(t)
	acct := account("r0")
	c := g.subClient(acct)
	ctx := context.Background()

	// First sync: the app folder's files, and the latest token as cursor.
	d, err := c.Delta(ctx, acct, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Changes) != 1 || d.Changes[0].RemoteID != "a" || d.Changes[0].Path != "/a.jpg" || d.HasMore ||
		!strings.HasPrefix(d.Cursor, "approot|") || !strings.HasSuffix(d.Cursor, "token=t1") {
		t.Fatalf("initial delta = %+v", d)
	}

	// Next: files directly in the app folder and every deletion (by id).
	d, err = c.Delta(ctx, acct, d.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Change{
		{Path: "/new.jpg", RemoteID: "new", Size: 5},
		{RemoteID: "gone", Deleted: true},
	}
	if len(d.Changes) != 2 || d.Changes[0] != want[0] || d.Changes[1] != want[1] || !strings.HasSuffix(d.Cursor, "token=t2") {
		t.Fatalf("delta = %+v", d)
	}

	// Expired token, or a cursor that is not a Graph URL: start over.
	for _, cursor := range []string{
		"approot|" + g.srv.URL + "/graph/me/drive/root/delta?token=stale", // expired token
		"approot|https://evil.example/x",                                  // not a Graph URL
		g.srv.URL + "/graph/me/drive/root/delta?token=t2",                 // old format, no folder id
	} {
		if _, err := c.Delta(ctx, acct, cursor); !errors.Is(err, provider.ErrCursorReset) {
			t.Fatalf("cursor %q: err=%v, want ErrCursorReset", cursor, err)
		}
	}
}

func TestDownloadFollowsRedirect(t *testing.T) {
	g := newSubGraph(t)
	acct := account("r0")
	body, err := g.subClient(acct).Download(context.Background(), acct, "a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = body.Close() }()
	if b, _ := io.ReadAll(body); string(b) != "abc" {
		t.Fatalf("content = %q", b)
	}
}

func TestFolderState(t *testing.T) {
	g := newSubGraph(t)
	a := account("r0")
	c := g.subClient(a)
	ctx := context.Background()
	cursor := "approot|" + g.srv.URL + "/graph/me/drive/root/delta?token=t1"
	for root, want := range map[string]provider.FolderState{
		"":     provider.FolderPresent,
		"gone": provider.FolderGone, // recycled or deleted: Graph can't tell
	} {
		g.root = root
		if state, err := c.FolderState(ctx, a, cursor); err != nil || state != want {
			t.Fatalf("root %q: FolderState = %v, %v; want %v", root, state, err, want)
		}
	}
	if state, err := c.FolderState(ctx, a, ""); err != nil || state != provider.FolderPresent {
		t.Fatalf("no cursor yet: %v, %v", state, err)
	}
}
