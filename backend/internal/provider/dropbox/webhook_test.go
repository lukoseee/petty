package dropbox

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"petty/internal/changes"
	"petty/internal/provider"
)

const testSecret = "app-secret"

var knownID = uuid.MustParse("11111111-1111-1111-1111-111111111111")

type lookup map[string]uuid.UUID

func (l lookup) FindByExternalID(_ context.Context, providerName, externalID string) ([]uuid.UUID, error) {
	if id, ok := l[externalID]; ok && providerName == Name {
		return []uuid.UUID{id}, nil
	}
	return nil, provider.ErrNotLinked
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

func newWebhook(t *testing.T) (http.Handler, *recorder) {
	t.Helper()
	rec := &recorder{}
	n := NewNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)), testSecret, lookup{"dbid:known": knownID}, rec)
	r := chi.NewRouter()
	n.RegisterRoutes(r)
	return r, rec
}

func sign(body string) string {
	mac := hmac.New(sha256.New, []byte(testSecret))
	mac.Write([]byte(body))
	return hex.EncodeToString(mac.Sum(nil))
}

func post(h http.Handler, body, signature string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, WebhookPath, strings.NewReader(body))
	req.Header.Set("X-Dropbox-Signature", signature)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestWebhookChallenge(t *testing.T) {
	h, _ := newWebhook(t)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, WebhookPath+"?challenge=abc123", nil))
	if w.Code != 200 || w.Body.String() != "abc123" {
		t.Fatalf("challenge: %d %q", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/plain" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing X-Content-Type-Options: nosniff")
	}

	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, WebhookPath, nil))
	if w.Code != 400 {
		t.Fatalf("no challenge: %d", w.Code)
	}
}

func TestWebhookValidSignatureEmitsEvent(t *testing.T) {
	h, rec := newWebhook(t)
	body := `{"list_folder":{"accounts":["dbid:known"]},"delta":{"users":[1]}}`
	if w := post(h, body, sign(body)); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	want := changes.AccountChanged{Provider: Name, ProviderAccountID: knownID}
	if len(rec.events) != 1 || rec.events[0] != want {
		t.Fatalf("events = %+v, want [%+v]", rec.events, want)
	}
}

func TestWebhookInvalidSignatureIsRejected(t *testing.T) {
	h, rec := newWebhook(t)
	body := `{"list_folder":{"accounts":["dbid:known"]}}`
	for name, sig := range map[string]string{
		"missing":       "",
		"not hex":       "zzz",
		"wrong secret":  hex.EncodeToString(hmac.New(sha256.New, []byte("other")).Sum([]byte(body))),
		"other body":    sign(`{"list_folder":{"accounts":[]}}`),
		"truncated hex": sign(body)[:10],
	} {
		if w := post(h, body, sig); w.Code != 403 {
			t.Errorf("%s: status %d, want 403", name, w.Code)
		}
	}
	if len(rec.events) != 0 {
		t.Fatalf("events emitted for invalid signatures: %+v", rec.events)
	}
}

func TestWebhookIgnoresUnknownAccounts(t *testing.T) {
	h, rec := newWebhook(t)
	body := `{"list_folder":{"accounts":["dbid:unknown","dbid:known"]}}`
	if w := post(h, body, sign(body)); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	if len(rec.events) != 1 || rec.events[0].ProviderAccountID != knownID {
		t.Fatalf("events = %+v, want only the known account", rec.events)
	}
}
