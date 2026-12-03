package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"petty/internal/crypto"
	"petty/internal/db/dbq"
)

// Account statuses (provider_accounts.status).
const (
	StatusActive      = "active"
	StatusNeedsReauth = "needs_reauth"
)

// ErrNotLinked means the storage account is not linked.
var ErrNotLinked = errors.New("provider: account not linked")

// LinkedAccount is the stored account row (without the token) plus the
// decrypted credentials for adapters.
type LinkedAccount struct {
	Account
	UserID            string
	ExternalAccountID string
	DisplayName       string
	Status            string
	CreatedAt         time.Time
	SyncCursor        string // "" until the first change sync
	// FolderTrashed: the app's folder is in the provider's trash; its files
	// are hidden and uploads skip the account.
	FolderTrashed bool
	// The provider's change subscription, if any ("" / zero when none).
	SubscriptionID        string
	SubscriptionExpiresAt time.Time
	SubscriptionResource  string // extra id to stop it (Google Drive's resourceId)
}

// Accounts manages provider_accounts rows and their encrypted refresh tokens.
type Accounts struct {
	q   *dbq.Queries
	box *crypto.Box

	onAccessLost atomic.Pointer[func(accountID uuid.UUID)]
}

func NewAccounts(q *dbq.Queries, box *crypto.Box) *Accounts {
	return &Accounts{q: q, box: box}
}

// List returns every linked account in link order. Background sync uses this.
func (a *Accounts) List(ctx context.Context) ([]LinkedAccount, error) {
	rows, err := a.q.ListProviderAccounts(ctx)
	return a.decodeAll(rows, err)
}

// ListByUser returns one person's linked accounts in link order.
func (a *Accounts) ListByUser(ctx context.Context, userID string) ([]LinkedAccount, error) {
	rows, err := a.q.ListProviderAccountsByUser(ctx, userID)
	return a.decodeAll(rows, err)
}

func (a *Accounts) decodeAll(rows []dbq.ProviderAccount, err error) ([]LinkedAccount, error) {
	if err != nil {
		return nil, err
	}
	accounts := make([]LinkedAccount, len(rows))
	for i, row := range rows {
		if accounts[i], err = a.decode(row); err != nil {
			return nil, err
		}
	}
	return accounts, nil
}

// ListActive returns the accounts uploads can go to for this user, in link
// order: connected, and with their folder not in the trash.
func (a *Accounts) ListActive(ctx context.Context, userID string) ([]LinkedAccount, error) {
	accounts, err := a.ListByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(accounts, func(acct LinkedAccount) bool {
		return acct.Status != StatusActive || acct.FolderTrashed
	}), nil
}

// GetForUser loads one account only if this user linked it.
func (a *Accounts) GetForUser(ctx context.Context, userID string, id uuid.UUID) (LinkedAccount, error) {
	row, err := a.q.GetProviderAccountForUser(ctx, dbq.GetProviderAccountForUserParams{ID: id, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return LinkedAccount{}, ErrNotLinked
	}
	if err != nil {
		return LinkedAccount{}, err
	}
	return a.decode(row)
}
func (a *Accounts) Get(ctx context.Context, id uuid.UUID) (LinkedAccount, error) {
	row, err := a.q.GetProviderAccount(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return LinkedAccount{}, ErrNotLinked
	}
	if err != nil {
		return LinkedAccount{}, err
	}
	return a.decode(row)
}

func (a *Accounts) decode(row dbq.ProviderAccount) (LinkedAccount, error) {
	token, err := a.box.Open(row.EncryptedRefreshToken, tokenAAD)
	if err != nil {
		return LinkedAccount{}, fmt.Errorf("decrypt refresh token for account %s: %w", row.ID, err)
	}
	return LinkedAccount{
		Account: Account{
			ID:           row.ID,
			Provider:     row.Provider,
			RefreshToken: string(token),
		},
		UserID:            row.UserID,
		ExternalAccountID: row.ExternalAccountID,
		DisplayName:       row.DisplayName,
		Status:            row.Status,
		CreatedAt:         row.CreatedAt,
		SyncCursor:        deref(row.SyncCursor),
		FolderTrashed:     row.FolderTrashed,

		SubscriptionID:        deref(row.ChangeSubscriptionID),
		SubscriptionExpiresAt: derefTime(row.ChangeSubscriptionExpiresAt),
		SubscriptionResource:  deref(row.ChangeSubscriptionResource),
	}, nil
}

// Link adds the account, or updates it if the same provider account is already
// linked, with an encrypted refresh token and marks it active. Uploads waiting
// for space are retried, since this account may have room.
func (a *Accounts) Link(ctx context.Context, userID, providerName string, res LinkResult) (dbq.ProviderAccount, error) {
	sealed, err := a.box.Seal([]byte(res.RefreshToken), tokenAAD)
	if err != nil {
		return dbq.ProviderAccount{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return dbq.ProviderAccount{}, err
	}
	row, err := a.q.UpsertProviderAccount(ctx, dbq.UpsertProviderAccountParams{
		ID:                    id,
		UserID:                userID,
		Provider:              providerName,
		ExternalAccountID:     res.ExternalAccountID,
		DisplayName:           res.DisplayName,
		EncryptedRefreshToken: sealed,
	})
	if err != nil {
		return dbq.ProviderAccount{}, err
	}
	if err := a.q.WakeMediaWaitingForSpace(ctx, userID); err != nil {
		return dbq.ProviderAccount{}, err
	}
	return row, nil
}

// Unlink deletes the account row, which clears provider_account_id on its
// media. The caller removes the local library entries it no longer needs.
func (a *Accounts) Unlink(ctx context.Context, id uuid.UUID) error {
	_, err := a.q.DeleteProviderAccount(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotLinked
	}
	return err
}

// FindByExternalID returns the Petty account ids a provider knows as
// externalID. Two users can link the same cloud account.
func (a *Accounts) FindByExternalID(ctx context.Context, providerName, externalID string) ([]uuid.UUID, error) {
	rows, err := a.q.ListProviderAccountsByExternalID(ctx, dbq.ListProviderAccountsByExternalIDParams{Provider: providerName, ExternalAccountID: externalID})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrNotLinked
	}
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	return ids, nil
}

// SetFolderTrashed records whether the account's folder is in the trash.
func (a *Accounts) SetFolderTrashed(ctx context.Context, accountID uuid.UUID, trashed bool) error {
	return a.q.SetProviderAccountFolderTrashed(ctx, dbq.SetProviderAccountFolderTrashedParams{ID: accountID, FolderTrashed: trashed})
}

// SaveSyncCursor records where the account's change sync stopped.
func (a *Accounts) SaveSyncCursor(ctx context.Context, accountID uuid.UUID, cursor string) error {
	var c *string
	if cursor != "" {
		c = &cursor
	}
	return a.q.SetProviderAccountSyncCursor(ctx, dbq.SetProviderAccountSyncCursorParams{ID: accountID, SyncCursor: c})
}

// FindBySubscription returns the id of the account a change subscription
// belongs to, or ErrNotLinked.
func (a *Accounts) FindBySubscription(ctx context.Context, providerName, subscriptionID string) (uuid.UUID, error) {
	row, err := a.q.GetProviderAccountBySubscription(ctx, dbq.GetProviderAccountBySubscriptionParams{Provider: providerName, ChangeSubscriptionID: &subscriptionID})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrNotLinked
	}
	if err != nil {
		return uuid.Nil, err
	}
	return row.ID, nil
}

// SaveSubscription records the account's change subscription ("" clears it).
func (a *Accounts) SaveSubscription(ctx context.Context, accountID uuid.UUID, subscriptionID string, expires time.Time) error {
	return a.SaveSubscriptionWithResource(ctx, accountID, subscriptionID, "", expires)
}

// SaveSubscriptionWithResource is SaveSubscription for providers that also
// need a resource id to stop the subscription later.
func (a *Accounts) SaveSubscriptionWithResource(ctx context.Context, accountID uuid.UUID, subscriptionID, resourceID string, expires time.Time) error {
	p := dbq.SetProviderAccountSubscriptionParams{ID: accountID}
	if subscriptionID != "" {
		p.ChangeSubscriptionID, p.ChangeSubscriptionExpiresAt = &subscriptionID, &expires
		if resourceID != "" {
			p.ChangeSubscriptionResource = &resourceID
		}
	}
	return a.q.SetProviderAccountSubscription(ctx, p)
}

func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

var _ TokenStore = (*Accounts)(nil)

// SaveRefreshToken replaces the account's stored refresh token (encrypted).
func (a *Accounts) SaveRefreshToken(ctx context.Context, accountID uuid.UUID, refreshToken string) error {
	sealed, err := a.box.Seal([]byte(refreshToken), tokenAAD)
	if err != nil {
		return err
	}
	return a.q.SetProviderAccountToken(ctx, dbq.SetProviderAccountTokenParams{ID: accountID, EncryptedRefreshToken: sealed})
}

// Quota returns the account's used and total bytes from the provider, with
// used at least what Petty has stored there: some providers update their
// figure late (Box's can lag by up to a day), which would show the account
// emptier than it is and let uploads be routed to it as if it were.
func (a *Accounts) Quota(ctx context.Context, sp StorageProvider, account Account) (Usage, error) {
	used, total, err := sp.Quota(ctx, account)
	if err != nil {
		return Usage{}, err
	}
	stored, err := a.q.StoredBytesForAccount(ctx, &account.ID)
	if err != nil {
		return Usage{}, err
	}
	return Usage{Used: max(used, stored), Total: total, Library: stored}, nil
}

// Usage is an account's storage in bytes. Total 0 means the provider reports
// no limit. Library is the part of Used that is Petty's originals.
type Usage struct {
	Used, Total, Library int64
}

// MarkNeedsReauth flags the account after the provider rejected its
// credentials, and calls the OnAccessLost callback if it was not flagged yet.
func (a *Accounts) MarkNeedsReauth(ctx context.Context, accountID uuid.UUID) error {
	n, err := a.q.SetProviderAccountStatus(ctx, dbq.SetProviderAccountStatusParams{ID: accountID, Status: StatusNeedsReauth})
	if err != nil {
		return err
	}
	if fn := a.onAccessLost.Load(); n > 0 && fn != nil {
		(*fn)(accountID)
	}
	return nil
}

// OnAccessLost sets fn to be called whenever an account becomes flagged,
// whichever call (an upload, a download, a quota read) found the token dead,
// so the sync worker can act on it at once (a Dropbox account's photos are
// removed then, for example).
func (a *Accounts) OnAccessLost(fn func(accountID uuid.UUID)) { a.onAccessLost.Store(&fn) }

// tokenAAD binds ciphertexts to their purpose (refresh tokens in provider_accounts).
var tokenAAD = []byte("provider_accounts.refresh_token")
