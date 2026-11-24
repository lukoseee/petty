package gdrive

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"unicloud/internal/changes"
	"unicloud/internal/provider"
)

// WebhookPath is where Google Drive sends push notifications.
const WebhookPath = "/webhooks/gdrive"

const (
	// channelLifetime stays under the one-week maximum for changes channels.
	channelLifetime = 7*24*time.Hour - time.Hour
	// renewWithin replaces channels expiring sooner than this (channels cannot
	// be extended, only replaced). The poller runs every few minutes.
	renewWithin = 2 * 24 * time.Hour
)

// ChannelStore is what the notifier needs from provider.Accounts.
type ChannelStore interface {
	Get(ctx context.Context, id uuid.UUID) (provider.LinkedAccount, error)
	List(ctx context.Context) ([]provider.LinkedAccount, error)
	SaveSubscriptionWithResource(ctx context.Context, accountID uuid.UUID, subscriptionID, resourceID string, expires time.Time) error
	FindBySubscription(ctx context.Context, providerName, subscriptionID string) (uuid.UUID, error)
}

// Notifier turns Drive push notifications into AccountChanged events. Each
// account gets a changes.watch channel (stored as its subscription: channel
// id, resourceId and expiry), replaced before it expires and stopped on
// unlink. Without a public HTTPS address (notifyURL "") it does nothing and
// only the fallback poll detects changes.
type Notifier struct {
	log       *slog.Logger
	client    *Client
	store     ChannelStore
	sink      changes.Dispatcher
	notifyURL string
	token     string // channel token, echoed in X-Goog-Channel-Token
	now       func() time.Time
}

var _ changes.ChangeNotifier = (*Notifier)(nil)

// NewNotifier returns a notifier. notifyURL is the public URL of WebhookPath
// ("" disables channels); token is a secret Drive echoes in every notification.
func NewNotifier(log *slog.Logger, client *Client, store ChannelStore, sink changes.Dispatcher, notifyURL, token string) *Notifier {
	return &Notifier{log: log, client: client, store: store, sink: sink, notifyURL: notifyURL, token: token, now: time.Now}
}

func (n *Notifier) Name() string { return Name }

func (n *Notifier) RegisterRoutes(r chi.Router) {
	r.Post(WebhookPath, n.handle)
}

// handle accepts a notification. The body is empty; everything is in headers.
// Only a 2xx counts as delivered, so answer quickly and sync later.
func (n *Notifier) handle(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Goog-Channel-Token")), []byte(n.token)) != 1 {
		http.Error(w, "invalid channel token", http.StatusForbidden)
		return
	}
	if r.Header.Get("X-Goog-Resource-State") == "sync" {
		w.WriteHeader(http.StatusOK) // sent once when a channel is created
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	id, err := n.store.FindBySubscription(ctx, Name, r.Header.Get("X-Goog-Channel-ID"))
	switch {
	case errors.Is(err, provider.ErrNotLinked):
		// A replaced or orphaned channel; it expires on its own.
	case err != nil:
		n.log.WarnContext(ctx, "look up account for drive notification", "err", err)
	default:
		n.sink.Dispatch(changes.AccountChanged{Provider: Name, ProviderAccountID: id})
	}
	w.WriteHeader(http.StatusOK)
}

// Subscribe opens a channel for a newly linked account.
func (n *Notifier) Subscribe(ctx context.Context, account provider.Account) error {
	if n.notifyURL == "" {
		return nil
	}
	acct, err := n.store.Get(ctx, account.ID)
	if err != nil {
		return err
	}
	return n.replace(ctx, acct)
}

// Unsubscribe stops the account's channel, if it has one.
func (n *Notifier) Unsubscribe(ctx context.Context, account provider.Account) error {
	acct, err := n.store.Get(ctx, account.ID)
	if errors.Is(err, provider.ErrNotLinked) {
		return nil
	}
	if err != nil || acct.SubscriptionID == "" {
		return err
	}
	return n.client.stopChannel(ctx, acct.Account, acct.SubscriptionID, acct.SubscriptionResource)
}

// RenewSubscriptions replaces channels close to expiry and opens missing ones.
func (n *Notifier) RenewSubscriptions(ctx context.Context) error {
	if n.notifyURL == "" {
		return nil
	}
	accounts, err := n.store.List(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, acct := range accounts {
		if acct.Provider != Name || acct.Status != provider.StatusActive {
			continue
		}
		if acct.SubscriptionID != "" && acct.SubscriptionExpiresAt.After(n.now().Add(renewWithin)) {
			continue
		}
		if err := n.replace(ctx, acct); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// replace opens a new channel, records it, then stops the old one. Overlap is
// harmless: a notification from the old channel no longer maps to an account.
func (n *Notifier) replace(ctx context.Context, acct provider.LinkedAccount) error {
	ch, err := n.client.watchChanges(ctx, acct.Account, n.notifyURL, n.token, n.now().Add(channelLifetime))
	if err != nil {
		return err
	}
	expires := time.UnixMilli(ch.Expiration)
	if ch.Expiration == 0 {
		expires = n.now().Add(channelLifetime)
	}
	if err := n.store.SaveSubscriptionWithResource(ctx, acct.ID, ch.ID, ch.ResourceID, expires); err != nil {
		_ = n.client.stopChannel(context.WithoutCancel(ctx), acct.Account, ch.ID, ch.ResourceID)
		return err
	}
	if acct.SubscriptionID != "" {
		if err := n.client.stopChannel(ctx, acct.Account, acct.SubscriptionID, acct.SubscriptionResource); err != nil {
			n.log.WarnContext(ctx, "stop replaced drive channel", "err", err)
		}
	}
	return nil
}
