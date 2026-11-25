package box

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"unicloud/internal/changes"
	"unicloud/internal/provider"
)

// hookStore is a one-account provider.Accounts stand-in.
type hookStore struct {
	mu   sync.Mutex
	acct provider.LinkedAccount
}

func (s *hookStore) Get(context.Context, uuid.UUID) (provider.LinkedAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.acct, nil
}

func (s *hookStore) List(context.Context) ([]provider.LinkedAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return []provider.LinkedAccount{s.acct}, nil
}

func (s *hookStore) SaveSubscriptionWithResource(_ context.Context, _ uuid.UUID, id, resource string, expires time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.acct.SubscriptionID, s.acct.SubscriptionResource, s.acct.SubscriptionExpiresAt = id, resource, expires
	return nil
}

func (s *hookStore) FindBySubscription(_ context.Context, _, id string) (uuid.UUID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" || id != s.acct.SubscriptionID {
		return uuid.Nil, provider.ErrNotLinked
	}
	return s.acct.ID, nil
}

type sink struct {
	mu     sync.Mutex
	events []changes.AccountChanged
}

func (s *sink) Dispatch(ev changes.AccountChanged) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
}

var keys = SignatureKeys{Primary: "pk", Secondary: "sk"}

func sign(key, body, ts string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(body))
	mac.Write([]byte(ts))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func newNotifier(b *boxAPI, store *hookStore, s *sink) *Notifier {
	return NewNotifier(discard, b.client(&tokenStore{}), store, s, "https://example.test"+WebhookPath, keys)
}

func linked() *hookStore {
	return &hookStore{acct: provider.LinkedAccount{Account: acct(), Status: provider.StatusActive}}
}

func TestWebhookSignatures(t *testing.T) {
	b := newBoxAPI(t)
	store := linked()
	store.acct.SubscriptionID = "hook-1"
	s := &sink{}
	n := newNotifier(b, store, s)
	r := chi.NewRouter()
	n.RegisterRoutes(r)

	body := `{"type":"webhook_event","trigger":"FILE.UPLOADED","webhook":{"id":"hook-1","type":"webhook"}}`
	now := time.Now().UTC().Format(time.RFC3339)
	old := time.Now().Add(-11 * time.Minute).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		name, ts, primary, secondary string
		want                         int
	}{
		{"primary key", now, sign("pk", body, now), "", 200},
		{"secondary key only (rotation)", now, "bogus", sign("sk", body, now), 200},
		{"wrong key", now, sign("other", body, now), "", 403},
		{"keys swapped", now, sign("sk", body, now), sign("pk", body, now), 403},
		{"stale delivery", old, sign("pk", body, old), "", 403},
		{"no signature", now, "", "", 403},
	} {
		req := httptest.NewRequest(http.MethodPost, WebhookPath, strings.NewReader(body))
		req.Header.Set("Box-Delivery-Timestamp", tc.ts)
		req.Header.Set("Box-Signature-Primary", tc.primary)
		req.Header.Set("Box-Signature-Secondary", tc.secondary)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
	if len(s.events) != 2 || s.events[0].ProviderAccountID != testAccountID {
		t.Fatalf("events = %+v; want one per accepted notification", s.events)
	}

	// An unknown webhook (replaced or orphaned) is accepted but ignored.
	unknown := strings.Replace(body, "hook-1", "hook-9", 1)
	req := httptest.NewRequest(http.MethodPost, WebhookPath, strings.NewReader(unknown))
	req.Header.Set("Box-Delivery-Timestamp", now)
	req.Header.Set("Box-Signature-Primary", sign("pk", unknown, now))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != 200 || len(s.events) != 2 {
		t.Fatalf("unknown webhook: %d, %d events", rec.Code, len(s.events))
	}
}

func TestWebhookLifecycle(t *testing.T) {
	b := newBoxAPI(t)
	store := linked()
	n := newNotifier(b, store, &sink{})
	ctx := context.Background()

	// Linking creates the folder and a webhook on it.
	if err := n.Subscribe(ctx, store.acct.Account); err != nil {
		t.Fatal(err)
	}
	folder := b.folder()
	first := store.acct.SubscriptionID
	if folder == nil || b.hooks[first].Target.ID != folder.id || store.acct.SubscriptionResource != folder.id {
		t.Fatalf("webhook %+v on folder %+v", b.hooks[first], folder)
	}
	store.acct.SyncCursor = folder.id + "|100"

	// Present and unchanged: nothing to do.
	if err := n.RenewSubscriptions(ctx); err != nil || store.acct.SubscriptionID != first {
		t.Fatalf("renew: %v, %s", err, store.acct.SubscriptionID)
	}

	// Deleted by Box (weeks without deliveries): recreated.
	delete(b.hooks, first)
	if err := n.RenewSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}
	second := store.acct.SubscriptionID
	if second == first || b.hooks[second].Target.ID != folder.id {
		t.Fatalf("not recreated: %s", second)
	}

	// Lost track of (409 on create): the existing one is replaced.
	store.acct.SubscriptionID = ""
	if err := n.RenewSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.hooks[second]; ok || len(b.hooks) != 1 {
		t.Fatalf("hooks = %+v", b.hooks)
	}

	// A new public URL (another ngrok address): moved there.
	n.notifyURL = "https://other.test" + WebhookPath
	if err := n.RenewSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}
	if h := b.hooks[store.acct.SubscriptionID]; h.Address != n.notifyURL || len(b.hooks) != 1 {
		t.Fatalf("hooks = %+v", b.hooks)
	}

	// While the folder is in the trash nothing is touched.
	store.acct.FolderTrashed = true
	delete(b.hooks, store.acct.SubscriptionID)
	if err := n.RenewSubscriptions(ctx); err != nil || len(b.hooks) != 0 {
		t.Fatalf("renewed while trashed: %v, %+v", err, b.hooks)
	}
	store.acct.FolderTrashed = false

	if err := n.RenewSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Unsubscribe(ctx, store.acct.Account); err != nil || len(b.hooks) != 0 {
		t.Fatalf("unsubscribe: %v, %+v", err, b.hooks)
	}
}

func TestWebhooksOffWithoutKeysOrURL(t *testing.T) {
	b := newBoxAPI(t)
	store := linked()
	for _, n := range []*Notifier{
		NewNotifier(discard, b.client(&tokenStore{}), store, &sink{}, "https://example.test"+WebhookPath, SignatureKeys{}),
		NewNotifier(discard, b.client(&tokenStore{}), store, &sink{}, "", keys),
	} {
		if err := n.Subscribe(context.Background(), store.acct.Account); err != nil || len(b.hooks) != 0 || len(b.items) != 0 {
			t.Fatalf("subscribed: %v, %+v", err, b.hooks)
		}
	}
}
