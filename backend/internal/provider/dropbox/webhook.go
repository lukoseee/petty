package dropbox

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"petty/internal/changes"
	"petty/internal/provider"
)

// WebhookPath is where Dropbox sends notifications. Register
// https://<public host>/webhooks/dropbox in the app console (Webhooks).
const WebhookPath = "/webhooks/dropbox"

// maxWebhookBody bounds a notification body (it lists account ids).
const maxWebhookBody = 1 << 20

// Notifier receives Dropbox webhooks and emits AccountChanged for each linked
// account they name. Dropbox subscriptions are app-wide: every account that
// linked the app is covered, so Subscribe, Unsubscribe and RenewSubscriptions
// do nothing.
type Notifier struct {
	log    *slog.Logger
	secret []byte // the app secret; Dropbox signs bodies with it
	lookup changes.AccountLookup
	sink   changes.Dispatcher
}

var _ changes.ChangeNotifier = (*Notifier)(nil)

func NewNotifier(log *slog.Logger, appSecret string, lookup changes.AccountLookup, sink changes.Dispatcher) *Notifier {
	return &Notifier{log: log, secret: []byte(appSecret), lookup: lookup, sink: sink}
}

func (n *Notifier) Name() string { return Name }

func (n *Notifier) RegisterRoutes(r chi.Router) {
	r.Get(WebhookPath, n.verify)
	r.Post(WebhookPath, n.notify)
}

func (n *Notifier) Subscribe(context.Context, provider.Account) error   { return nil }
func (n *Notifier) Unsubscribe(context.Context, provider.Account) error { return nil }
func (n *Notifier) RenewSubscriptions(context.Context) error            { return nil }

// verify answers Dropbox's one-time endpoint check by echoing the challenge.
func (n *Notifier) verify(w http.ResponseWriter, r *http.Request) {
	challenge := r.URL.Query().Get("challenge")
	if challenge == "" {
		http.Error(w, "missing challenge", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.WriteString(w, challenge)
}

type notification struct {
	ListFolder struct {
		Accounts []string `json:"accounts"`
	} `json:"list_folder"`
}

// notify checks the signature, emits events and answers 200 right away.
// Syncing happens later in the dispatcher: Dropbox wants a reply within 10s.
func (n *Notifier) notify(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBody))
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	if !n.validSignature(body, r.Header.Get("X-Dropbox-Signature")) {
		http.Error(w, "invalid signature", http.StatusForbidden)
		return
	}
	var msg notification
	if err := json.Unmarshal(body, &msg); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	for _, dbxID := range msg.ListFolder.Accounts {
		ids, err := n.lookup.FindByExternalID(ctx, Name, dbxID)
		switch {
		case errors.Is(err, provider.ErrNotLinked):
			continue // not (or no longer) linked here
		case err != nil:
			// The fallback poll covers it; don't make Dropbox retry the rest.
			n.log.WarnContext(ctx, "look up account for dropbox webhook", "err", err)
			continue
		}
		for _, id := range ids {
			n.sink.Dispatch(changes.AccountChanged{Provider: Name, ProviderAccountID: id})
		}
	}
	w.WriteHeader(http.StatusOK)
}

// validSignature checks X-Dropbox-Signature: hex HMAC-SHA256 of the raw body
// keyed with the app secret, compared in constant time.
func (n *Notifier) validSignature(body []byte, header string) bool {
	got, err := hex.DecodeString(header)
	if err != nil || len(got) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, n.secret)
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}
