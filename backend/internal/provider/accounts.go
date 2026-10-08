package provider

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"unicloud/internal/crypto"
	"unicloud/internal/db/dbq"
)

// Account statuses (provider_accounts.status).
const (
	StatusActive      = "active"
	StatusNeedsReauth = "needs_reauth"
)

// ErrNotLinked means no storage account is linked.
var ErrNotLinked = errors.New("provider: no linked account")

// LinkedAccount is the stored account row (without the token) plus the
// decrypted credentials for adapters.
type LinkedAccount struct {
	Account
	ExternalAccountID string
	DisplayName       string
	Status            string
	CreatedAt         time.Time
}

// Accounts manages provider_accounts rows and their encrypted refresh tokens.
type Accounts struct {
	q   *dbq.Queries
	box *crypto.Box
}

func NewAccounts(q *dbq.Queries, box *crypto.Box) *Accounts {
	return &Accounts{q: q, box: box}
}

// Current loads and decrypts the linked account (there is at most one).
func (a *Accounts) Current(ctx context.Context) (LinkedAccount, error) {
	row, err := a.q.GetProviderAccount(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return LinkedAccount{}, ErrNotLinked
	}
	if err != nil {
		return LinkedAccount{}, err
	}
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
		ExternalAccountID: row.ExternalAccountID,
		DisplayName:       row.DisplayName,
		Status:            row.Status,
		CreatedAt:         row.CreatedAt,
	}, nil
}

// Link stores (or replaces) the account with an encrypted refresh token and
// marks it active. Media whose account link was removed earlier are
// re-attached to it.
func (a *Accounts) Link(ctx context.Context, providerName string, res LinkResult) (dbq.ProviderAccount, error) {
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
		Provider:              providerName,
		ExternalAccountID:     res.ExternalAccountID,
		DisplayName:           res.DisplayName,
		EncryptedRefreshToken: sealed,
	})
	if err != nil {
		return dbq.ProviderAccount{}, err
	}
	if _, err := a.q.AttachOrphanedMedia(ctx, &row.ID); err != nil {
		return dbq.ProviderAccount{}, err
	}
	return row, nil
}

// Unlink deletes the account row. Media keep their remote ids; their
// originals become unavailable until an account is linked again.
func (a *Accounts) Unlink(ctx context.Context) error {
	_, err := a.q.DeleteProviderAccount(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotLinked
	}
	return err
}

// MarkNeedsReauth flags the account after the provider rejected its credentials.
func (a *Accounts) MarkNeedsReauth(ctx context.Context, accountID uuid.UUID) error {
	return a.q.SetProviderAccountStatus(ctx, dbq.SetProviderAccountStatusParams{ID: accountID, Status: StatusNeedsReauth})
}

// tokenAAD binds ciphertexts to their purpose (refresh tokens in provider_accounts).
var tokenAAD = []byte("provider_accounts.refresh_token")
