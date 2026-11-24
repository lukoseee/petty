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
	MarkNeedsReauth(ctx context.Context, accountID uuid.UUID) error
	SetFolderTrashed(ctx context.Context, accountID uuid.UUID, trashed bool) error
}

// ChangeHandler applies one page of changes to the library.
type ChangeHandler interface {
	Apply(ctx context.Context, account provider.LinkedAccount, changes []provider.Change) error
	// ForgetAccountFiles removes the library entries of everything stored in
	// the account, without contacting the provider.
	ForgetAccountFiles(ctx context.Context, account provider.LinkedAccount) error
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
	src, ok := s.sources[acct.Provider]
	if !ok {
		return nil // provider without change sync yet
	}
	// Where the app's folder is, for providers that can tell (with a token
	// that may still work even if an upload already flagged the account).
	if fs, ok := src.(provider.FolderStater); ok {
		state, err := fs.FolderState(ctx, acct.Account, acct.SyncCursor)
		switch {
		case errors.Is(err, provider.ErrNeedsReauth):
			return s.lostAccess(ctx, acct, src, err)
		case err != nil:
			return fmt.Errorf("check storage folder: %w", err)
		case state == provider.FolderGone:
			return s.lostAccess(ctx, acct, src, provider.ErrFolderGone)
		case state == provider.FolderTrashed:
			// Hide its files until it is restored. No delta meanwhile: the
			// feed would report the trashed files as deletions.
			if !acct.FolderTrashed {
				s.log.Info("storage folder moved to the trash; hiding its files", "account_id", acct.ID)
				return s.accounts.SetFolderTrashed(ctx, acct.ID, true)
			}
			return nil
		case acct.FolderTrashed:
			s.log.Info("storage folder restored from the trash", "account_id", acct.ID)
			if err := s.accounts.SetFolderTrashed(ctx, acct.ID, false); err != nil {
				return err
			}
		}
	}
	if acct.Status != provider.StatusActive {
		// Nothing can be read until the user reconnects. Access may have been
		// lost by another call (an upload, a download) before this sync.
		return s.accessLost(ctx, acct, src, false)
	}

	cursor, reset := acct.SyncCursor, false
	for range maxPages {
		d, err := src.Delta(ctx, acct.Account, cursor)
		if errors.Is(err, provider.ErrCursorReset) && !reset {
			s.log.Info("delta cursor expired; resyncing from the start", "account_id", acct.ID)
			cursor, reset = "", true
			continue
		}
		if errors.Is(err, provider.ErrNeedsReauth) {
			return s.lostAccess(ctx, acct, src, err)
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

// lostAccess flags the account for reconnecting now, so the banner shows
// without waiting for some other call to hit the dead token, then clears its
// library entries where that applies (see accessLost).
func (s *DeltaSyncer) lostAccess(ctx context.Context, acct provider.LinkedAccount, src provider.DeltaSource, cause error) error {
	if acct.Status == provider.StatusActive {
		if err := s.accounts.MarkNeedsReauth(ctx, acct.ID); err != nil {
			return err
		}
		s.log.Warn("lost access to storage account", "account_id", acct.ID, "provider", acct.Provider, "err", cause)
	}
	return s.accessLost(ctx, acct, src, errors.Is(cause, provider.ErrFolderGone))
}

// accessLost clears the account's library entries when its folder is known to
// be gone (folderGone), or for providers where lost access means that
// (provider.AccessLossClearsLibrary), and clears the cursor so reconnecting
// lists the folder from the start and re-imports what is still there. Others
// keep their entries: their tokens also expire for ordinary reasons. Safe to
// repeat.
func (s *DeltaSyncer) accessLost(ctx context.Context, acct provider.LinkedAccount, src provider.DeltaSource, folderGone bool) error {
	p, ok := src.(provider.AccessLossClearsLibrary)
	if !folderGone && (!ok || !p.AccessLossClearsLibrary()) {
		return nil
	}
	if err := s.handler.ForgetAccountFiles(ctx, acct); err != nil {
		return fmt.Errorf("forget files of disconnected account: %w", err)
	}
	if acct.FolderTrashed {
		if err := s.accounts.SetFolderTrashed(ctx, acct.ID, false); err != nil {
			return err
		}
	}
	if acct.SyncCursor != "" {
		return s.accounts.SaveSyncCursor(ctx, acct.ID, "")
	}
	return nil
}
