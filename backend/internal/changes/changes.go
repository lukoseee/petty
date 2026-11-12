// Package changes detects changes made directly in linked storage accounts
// and syncs them, independently of which provider sent the notification.
//
// The flow:
//
//	provider webhook ──► ChangeNotifier ──AccountChanged──► Dispatcher ──(debounced)──► Syncer
//	fallback Poller ───────────────────────AccountChanged──┘                              │
//	                                                                provider.DeltaSource ◄┘
//
// Notifiers never sync anything: they only emit AccountChanged. The Syncer
// asks the provider what changed (provider.DeltaSource) and keeps a cursor per
// account. Adding a provider means a notifier and a Delta method; the sync
// logic does not change.
package changes

import (
	"context"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"unicloud/internal/provider"
)

// AccountChanged says something changed in a linked account.
type AccountChanged struct {
	Provider string
	// ProviderAccountID is Unicloud's id for the account (provider_accounts.id).
	ProviderAccountID uuid.UUID
}

// Dispatcher receives change events. SyncDispatcher is the in-process
// implementation; a real queue can implement it later.
type Dispatcher interface {
	Dispatch(AccountChanged)
}

// ChangeNotifier turns a provider's change notifications into AccountChanged
// events.
type ChangeNotifier interface {
	Name() string
	// RegisterRoutes mounts the provider's webhook endpoint(s) on the root
	// router (outside /api).
	RegisterRoutes(r chi.Router)
	// Subscribe starts notifications for a newly linked account. A no-op for
	// providers whose subscriptions are app-wide (Dropbox).
	Subscribe(ctx context.Context, account provider.Account) error
	// Unsubscribe stops notifications for an account being unlinked.
	Unsubscribe(ctx context.Context, account provider.Account) error
	// RenewSubscriptions extends subscriptions that expire (Google Drive
	// channels, OneDrive subscriptions). Called periodically.
	RenewSubscriptions(ctx context.Context) error
}

// AccountLookup resolves the account id a provider uses in its notifications
// to Unicloud's account id. It returns provider.ErrNotLinked for unknown ones.
type AccountLookup interface {
	FindByExternalID(ctx context.Context, providerName, externalID string) (uuid.UUID, error)
}

// Syncer brings one account up to date.
type Syncer interface {
	SyncAccount(ctx context.Context, accountID uuid.UUID) error
}
