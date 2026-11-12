package onedrive

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"unicloud/internal/changes"
	"unicloud/internal/provider"
)

// WebhookPath is where Microsoft Graph sends change notifications.
const WebhookPath = "/webhooks/onedrive"

const (
	// subscriptionLifetime stays under the driveItem maximum of 42,300 minutes.
	subscriptionLifetime = 29 * 24 * time.Hour
	// renewWithin renews subscriptions expiring sooner than this. The poller
	// calls RenewSubscriptions every few minutes, so this leaves days of slack.
	renewWithin = 3 * 24 * time.Hour
	// maxNotificationBody bounds a notification POST.
	maxNotificationBody = 1 << 20
)

// SubscriptionStore is what the notifier needs from provider.Accounts.
type SubscriptionStore interface {
	Get(ctx context.Context, id uuid.UUID) (provider.LinkedAccount, error)
	List(ctx context.Context) ([]provider.LinkedAccount, error)
	SaveSubscription(ctx context.Context, accountID uuid.UUID, subscriptionID string, expires time.Time) error
	FindBySubscription(ctx context.Context, providerName, subscriptionID string) (uuid.UUID, error)
}

// Notifier turns Microsoft Graph change notifications into AccountChanged
// events. Unlike Dropbox, Graph needs a subscription per account: created on
// link, renewed before it expires (under 30 days), deleted on unlink.
//
// Subscriptions need a public HTTPS notificationUrl. Without one (notifyURL
// "") the notifier does nothing and only the fallback poll detects changes.
type Notifier struct {
	log         *slog.Logger
	client      *Client
	store       SubscriptionStore
	sink        changes.Dispatcher
	notifyURL   string
	clientState string
	now         func() time.Time
}

var _ changes.ChangeNotifier = (*Notifier)(nil)

// NewNotifier returns a notifier. notifyURL is the public URL of WebhookPath
// ("" disables subscriptions); clientState is the secret Graph echoes in every
// notification (at most 128 characters).
func NewNotifier(log *slog.Logger, client *Client, store SubscriptionStore, sink changes.Dispatcher, notifyURL, clientState string) *Notifier {
	return &Notifier{log: log, client: client, store: store, sink: sink, notifyURL: notifyURL, clientState: clientState, now: time.Now}
}

func (n *Notifier) Name() string { return Name }

func (n *Notifier) RegisterRoutes(r chi.Router) {
	r.Post(WebhookPath, n.handle)
}

// handle answers Graph's validation request or accepts notifications. Graph
// wants a 2xx within 3 seconds, so syncing happens later in the dispatcher.
func (n *Notifier) handle(w http.ResponseWriter, r *http.Request) {
	// Validation (when a subscription is created): echo the URL-decoded token
	// as plain text within 10 seconds.
	if token := r.URL.Query().Get("validationToken"); token != "" {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.WriteString(w, token)
		return
	}

	var msg struct {
		Value []struct {
			SubscriptionID string `json:"subscriptionId"`
			ClientState    string `json:"clientState"`
		} `json:"value"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxNotificationBody)).Decode(&msg); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	for _, v := range msg.Value {
		if subtle.ConstantTimeCompare([]byte(v.ClientState), []byte(n.clientState)) != 1 {
			n.log.WarnContext(ctx, "onedrive notification with wrong clientState ignored", "subscription_id", v.SubscriptionID)
			continue
		}
		id, err := n.store.FindBySubscription(ctx, Name, v.SubscriptionID)
		switch {
		case errors.Is(err, provider.ErrNotLinked):
			continue // an old subscription; it expires on its own
		case err != nil:
			n.log.WarnContext(ctx, "look up account for onedrive notification", "err", err)
			continue
		}
		n.sink.Dispatch(changes.AccountChanged{Provider: Name, ProviderAccountID: id})
	}
	w.WriteHeader(http.StatusAccepted)
}

// Subscribe creates (or renews) the account's subscription.
func (n *Notifier) Subscribe(ctx context.Context, account provider.Account) error {
	if n.notifyURL == "" {
		return nil
	}
	acct, err := n.store.Get(ctx, account.ID)
	if err != nil {
		return err
	}
	return n.ensure(ctx, acct)
}

// Unsubscribe deletes the account's subscription, if it has one.
func (n *Notifier) Unsubscribe(ctx context.Context, account provider.Account) error {
	acct, err := n.store.Get(ctx, account.ID)
	if errors.Is(err, provider.ErrNotLinked) {
		return nil
	}
	if err != nil || acct.SubscriptionID == "" {
		return err
	}
	return n.client.deleteSubscription(ctx, acct.Account, acct.SubscriptionID)
}

// RenewSubscriptions renews subscriptions close to expiry and creates missing
// ones (for accounts linked while no public URL was set, or whose subscription
// lapsed).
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
		if err := n.ensure(ctx, acct); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ensure leaves the account with a subscription valid for subscriptionLifetime.
func (n *Notifier) ensure(ctx context.Context, acct provider.LinkedAccount) error {
	expires := n.now().Add(subscriptionLifetime)
	if acct.SubscriptionID != "" {
		sub, err := n.client.renewSubscription(ctx, acct.Account, acct.SubscriptionID, expires)
		if err == nil {
			return n.store.SaveSubscription(ctx, acct.ID, sub.ID, sub.Expires)
		}
		if !errors.Is(err, provider.ErrNotFound) {
			return err
		}
		// Expired or deleted at Microsoft: create a new one.
	}
	sub, err := n.client.createSubscription(ctx, acct.Account, n.notifyURL, n.clientState, expires)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict {
		// Graph allows one subscription per resource and change type; one
		// exists already (e.g. its id was lost in a database reset). Adopt it.
		sub, err = n.adopt(ctx, acct, expires)
	}
	if err != nil {
		return err
	}
	return n.store.SaveSubscription(ctx, acct.ID, sub.ID, sub.Expires)
}

func (n *Notifier) adopt(ctx context.Context, acct provider.LinkedAccount, expires time.Time) (subscription, error) {
	subs, err := n.client.listSubscriptions(ctx, acct.Account)
	if err != nil {
		return subscription{}, err
	}
	for _, s := range subs {
		if s.Resource == subscriptionResource && s.NotificationURL == n.notifyURL {
			return n.client.renewSubscription(ctx, acct.Account, s.ID, expires)
		}
	}
	return subscription{}, errors.New("onedrive: subscription conflict, but no matching subscription found")
}
