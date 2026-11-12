package changes

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"unicloud/internal/provider"
)

// maxPages bounds one sync run; the rest is picked up by the next event.
const maxPages = 100

// AccountStore is what the DeltaSyncer needs from provider.Accounts.
type AccountStore interface {
	Get(ctx context.Context, id uuid.UUID) (provider.LinkedAccount, error)
	SaveSyncCursor(ctx context.Context, accountID uuid.UUID, cursor string) error
}

// ChangeHandler applies one page of changes to the library.
type ChangeHandler interface {
	Apply(ctx context.Context, account provider.LinkedAccount, changes []provider.Change) error
}

// DeltaSyncer is the sync worker: it pages through an account's changes
// from its stored cursor, hands each page to the handler, then saves the new
// cursor (so a failure re-fetches that page rather than skipping it).
type DeltaSyncer struct {
	log      *slog.Logger
	accounts AccountStore
	sources  map[string]provider.DeltaSource
	handler  ChangeHandler
}

var _ Syncer = (*DeltaSyncer)(nil)

func NewDeltaSyncer(log *slog.Logger, accounts AccountStore, sources map[string]provider.DeltaSource, handler ChangeHandler) *DeltaSyncer {
	return &DeltaSyncer{log: log, accounts: accounts, sources: sources, handler: handler}
}

func (s *DeltaSyncer) SyncAccount(ctx context.Context, accountID uuid.UUID) error {
	acct, err := s.accounts.Get(ctx, accountID)
	if errors.Is(err, provider.ErrNotLinked) {
		return nil // unlinked since the event
	}
	if err != nil {
		return err
	}
	if acct.Status != provider.StatusActive {
		return nil // nothing can be read until the user reconnects
	}
	src, ok := s.sources[acct.Provider]
	if !ok {
		return nil // provider without change sync yet
	}

	cursor, reset := acct.SyncCursor, false
	for range maxPages {
		d, err := src.Delta(ctx, acct.Account, cursor)
		if errors.Is(err, provider.ErrCursorReset) && !reset {
			s.log.Info("delta cursor expired; resyncing from the start", "account_id", acct.ID)
			cursor, reset = "", true
			continue
		}
		if err != nil {
			return fmt.Errorf("delta: %w", err)
		}
		if err := s.handler.Apply(ctx, acct, d.Changes); err != nil {
			return fmt.Errorf("apply changes: %w", err)
		}
		if err := s.accounts.SaveSyncCursor(ctx, acct.ID, d.Cursor); err != nil {
			return fmt.Errorf("save cursor: %w", err)
		}
		cursor = d.Cursor
		if !d.HasMore {
			return nil
		}
	}
	return nil
}

// LogChanges is the ChangeHandler for now: it only logs what changed.
//
// TODO: apply changes to the library, e.g. forget media whose original was
// deleted at the provider, and decide whether files added outside Unicloud
// should be imported.
type LogChanges struct{ Log *slog.Logger }

func (h LogChanges) Apply(ctx context.Context, account provider.LinkedAccount, changes []provider.Change) error {
	if len(changes) == 0 {
		return nil
	}
	deleted := 0
	for _, c := range changes {
		if c.Deleted {
			deleted++
		}
	}
	h.Log.InfoContext(ctx, "remote changes", "account_id", account.ID, "provider", account.Provider,
		"changed", len(changes)-deleted, "deleted", deleted)
	return nil
}
