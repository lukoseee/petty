package box

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"unicloud/internal/changes"
	"unicloud/internal/provider"
)

// WebhookPath is where Box sends webhook notifications.
const WebhookPath = "/webhooks/box"

// maxDeliveryAge rejects replayed notifications, as Box recommends.
const maxDeliveryAge = 10 * time.Minute

// triggers are the events on the Unicloud folder that start a sync.
var triggers = []string{
	"FILE.UPLOADED", "FILE.COPIED", "FILE.MOVED", "FILE.RENAMED",
	"FILE.TRASHED", "FILE.RESTORED", "FILE.DELETED",
	"FOLDER.TRASHED", "FOLDER.RESTORED", "FOLDER.DELETED",
}

// WebhookStore is what the notifier needs from provider.Accounts.
type WebhookStore interface {
	Get(ctx context.Context, id uuid.UUID) (provider.LinkedAccount, error)
	List(ctx context.Context) ([]provider.LinkedAccount, error)
	SaveSubscriptionWithResource(ctx context.Context, accountID uuid.UUID, subscriptionID, resourceID string, expires time.Time) error
	FindBySubscription(ctx context.Context, providerName, subscriptionID string) (uuid.UUID, error)
}

// SignatureKeys are the app's webhook signature keys (Box developer console →
// the app's Webhooks tab → Manage signature keys).
type SignatureKeys struct{ Primary, Secondary string }

// Notifier turns Box webhook notifications into AccountChanged events. Box
// does not allow webhooks on the root folder, so each account gets one on its
// Unicloud folder (stored as its subscription: webhook id, and the folder id
// as the resource). Box webhooks do not expire; a missing one (deleted by
// Box after weeks without deliveries, or the folder replaced) is recreated
// by the poll. Without a public HTTPS address or signature keys it does
// nothing and only polling detects changes.
type Notifier struct {
	log       *slog.Logger
	client    *Client
	store     WebhookStore
	sink      changes.Dispatcher
	notifyURL string
	keys      SignatureKeys
	now       func() time.Time
}

var _ changes.ChangeNotifier = (*Notifier)(nil)

// NewNotifier returns a notifier. notifyURL is the public URL of WebhookPath
// ("" disables webhooks), keys verify each notification.
func NewNotifier(log *slog.Logger, client *Client, store WebhookStore, sink changes.Dispatcher, notifyURL string, keys SignatureKeys) *Notifier {
	if keys.Primary == "" && keys.Secondary == "" {
		notifyURL = "" // notifications could not be verified
	}
	return &Notifier{log: log, client: client, store: store, sink: sink, notifyURL: notifyURL, keys: keys, now: time.Now}
}

func (n *Notifier) Name() string { return Name }

func (n *Notifier) RegisterRoutes(r chi.Router) {
	r.Post(WebhookPath, n.handle)
}

// handle verifies and accepts a notification. Only a 2xx counts as
// delivered, so answer quickly and sync later.
func (n *Notifier) handle(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "unreadable body", http.StatusBadRequest)
		return
	}
	if !n.verify(r.Header, body) {
		http.Error(w, "invalid signature", http.StatusForbidden)
		return
	}
	var ev struct {
		Trigger string `json:"trigger"`
		Webhook struct {
			ID string `json:"id"`
		} `json:"webhook"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	id, err := n.store.FindBySubscription(ctx, Name, ev.Webhook.ID)
	switch {
	case errors.Is(err, provider.ErrNotLinked):
		// A replaced or orphaned webhook.
	case err != nil:
		n.log.WarnContext(ctx, "look up account for box notification", "err", err)
	default:
		// Also for WEBHOOK.DELETED / NO_ACTIVE_SESSION: the sync finds out
		// whether access is gone, and the poll recreates the webhook.
		n.sink.Dispatch(changes.AccountChanged{Provider: Name, ProviderAccountID: id})
	}
	w.WriteHeader(http.StatusOK)
}

// verify checks the delivery timestamp's age and that either signature is
// an HMAC-SHA256 of body + timestamp under the matching key.
func (n *Notifier) verify(h http.Header, body []byte) bool {
	ts := h.Get("Box-Delivery-Timestamp")
	at, err := time.Parse(time.RFC3339, ts)
	if err != nil || n.now().Sub(at) > maxDeliveryAge {
		return false
	}
	check := func(key, sig string) bool {
		if key == "" || sig == "" {
			return false
		}
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write(body)
		mac.Write([]byte(ts))
		want := base64.StdEncoding.EncodeToString(mac.Sum(nil))
		return hmac.Equal([]byte(want), []byte(sig))
	}
	return check(n.keys.Primary, h.Get("Box-Signature-Primary")) || check(n.keys.Secondary, h.Get("Box-Signature-Secondary"))
}

// Subscribe adds a webhook for a newly linked account, creating its
// Unicloud folder if needed (webhooks need an existing target).
func (n *Notifier) Subscribe(ctx context.Context, account provider.Account) error {
	if n.notifyURL == "" {
		return nil
	}
	acct, err := n.store.Get(ctx, account.ID)
	if err != nil {
		return err
	}
	folder := cursorFolder(acct.SyncCursor)
	if folder == "" {
		if folder, err = n.client.folderID(ctx, acct.Account); err != nil {
			return err
		}
	}
	return n.ensure(ctx, acct, folder)
}

// Unsubscribe deletes the account's webhook, if it has one.
func (n *Notifier) Unsubscribe(ctx context.Context, account provider.Account) error {
	acct, err := n.store.Get(ctx, account.ID)
	if errors.Is(err, provider.ErrNotLinked) {
		return nil
	}
	if err != nil || acct.SubscriptionID == "" {
		return err
	}
	return n.client.deleteWebhook(ctx, acct.Account, acct.SubscriptionID)
}

// RenewSubscriptions recreates missing webhooks and moves them to a new
// folder. It only uses the folder recorded by the last sync, never creating
// one: while the folder is in the trash a lookup would not find it.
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
		folder := cursorFolder(acct.SyncCursor)
		if acct.Provider != Name || acct.Status != provider.StatusActive || acct.FolderTrashed || folder == "" {
			continue
		}
		if err := n.ensure(ctx, acct, folder); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ensure makes the account's webhook one that exists on folder and points at
// notifyURL.
func (n *Notifier) ensure(ctx context.Context, acct provider.LinkedAccount, folder string) error {
	if acct.SubscriptionID != "" {
		hook, err := n.client.getWebhook(ctx, acct.Account, acct.SubscriptionID)
		switch {
		case err == nil && hook.Target.ID == folder && hook.Address == n.notifyURL:
			return nil
		case err == nil:
			if err := n.client.deleteWebhook(ctx, acct.Account, acct.SubscriptionID); err != nil {
				return err
			}
		case !errors.Is(err, provider.ErrNotFound):
			return err
		}
	}
	id, err := n.client.createWebhook(ctx, acct.Account, folder, n.notifyURL)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict {
		// One webhook per folder and app: replace one we lost track of.
		old, ferr := n.client.findWebhook(ctx, acct.Account, folder)
		if ferr != nil {
			return ferr
		}
		if old != "" {
			if err := n.client.deleteWebhook(ctx, acct.Account, old); err != nil {
				return err
			}
		}
		id, err = n.client.createWebhook(ctx, acct.Account, folder, n.notifyURL)
	}
	if err != nil {
		return err
	}
	// Box webhooks do not expire; the date only satisfies the column.
	if err := n.store.SaveSubscriptionWithResource(ctx, acct.ID, id, folder, n.now().AddDate(100, 0, 0)); err != nil {
		_ = n.client.deleteWebhook(context.WithoutCancel(ctx), acct.Account, id)
		return err
	}
	return nil
}

func cursorFolder(cursor string) string {
	folder, _, _ := strings.Cut(cursor, "|")
	return folder
}

// ---------------------------------------------------------------------------
// Webhook API

type webhook struct {
	ID     string `json:"id"`
	Target struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	} `json:"target"`
	Address string `json:"address"`
}

func (c *Client) webhookURL(id string) string {
	return c.apiURL + "/2.0/webhooks/" + url.PathEscape(id)
}

func (c *Client) createWebhook(ctx context.Context, account provider.Account, folder, address string) (string, error) {
	body, err := jsonBody(map[string]any{
		"target":   map[string]string{"id": folder, "type": "folder"},
		"address":  address,
		"triggers": triggers,
	})
	if err != nil {
		return "", err
	}
	var hook webhook
	if _, err := c.do(ctx, account, request{method: http.MethodPost, url: c.apiURL + "/2.0/webhooks", body: body, contentType: "application/json"}, &hook, false); err != nil {
		return "", err
	}
	return hook.ID, nil
}

func (c *Client) getWebhook(ctx context.Context, account provider.Account, id string) (webhook, error) {
	var hook webhook
	_, err := c.do(ctx, account, request{method: http.MethodGet, url: c.webhookURL(id)}, &hook, false)
	return hook, err
}

// deleteWebhook deletes a webhook; a missing one counts as deleted.
func (c *Client) deleteWebhook(ctx context.Context, account provider.Account, id string) error {
	_, err := c.do(ctx, account, request{method: http.MethodDelete, url: c.webhookURL(id)}, nil, false)
	if errors.Is(err, provider.ErrNotFound) {
		return nil
	}
	return err
}

// findWebhook returns the id of the app's webhook on folder, or "".
func (c *Client) findWebhook(ctx context.Context, account provider.Account, folder string) (string, error) {
	marker := ""
	for {
		u := c.apiURL + "/2.0/webhooks?limit=1000"
		if marker != "" {
			u += "&marker=" + url.QueryEscape(marker)
		}
		var page struct {
			Entries    []webhook `json:"entries"`
			NextMarker string    `json:"next_marker"`
		}
		if _, err := c.do(ctx, account, request{method: http.MethodGet, url: u}, &page, false); err != nil {
			return "", err
		}
		for _, h := range page.Entries {
			if h.Target.Type == "folder" && h.Target.ID == folder {
				return h.ID, nil
			}
		}
		if marker = page.NextMarker; marker == "" {
			return "", nil
		}
	}
}
