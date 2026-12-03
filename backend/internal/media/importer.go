package media

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"petty/internal/changes"
	"petty/internal/db/dbq"
	"petty/internal/provider"
)

// Importer applies changes made directly in a storage account to the library
// (a changes.ChangeHandler):
//
//   - a new photo or video becomes a library item: it is downloaded to staging
//     and the worker renders its thumbnails, but does not upload it again;
//   - a file replaced with different content is re-imported as a new item;
//   - a deleted file (or folder) removes its items, leaving nothing remote to
//     delete. Deletions are matched by file id if the provider gives one,
//     else by path.
//
// Petty's own uploads show up as changes too and are recognised by file id,
// by their name (the media id) while still uploading, or by content hash.
type Importer struct {
	s    *Service
	wake func() // optional: nudge workers after importing
}

var _ changes.ChangeHandler = (*Importer)(nil)

// Importer returns the change handler for this library.
func (s *Service) Importer(wake func()) *Importer {
	return &Importer{s: s, wake: wake}
}

// Apply handles one page of changes. A file that is not a photo or video is
// skipped; a failed download returns an error, so the page is fetched again
// on the next sync (already-imported files are recognised then).
func (im *Importer) Apply(ctx context.Context, acct provider.LinkedAccount, changes []provider.Change) error {
	imported := 0
	for _, c := range changes {
		if c.Deleted {
			if err := im.forget(ctx, acct, c); err != nil {
				return err
			}
			continue
		}
		ok, err := im.importFile(ctx, acct, c)
		if err != nil {
			return fmt.Errorf("import %s: %w", c.Path, err)
		}
		if ok {
			imported++
		}
	}
	if imported > 0 {
		im.s.log.InfoContext(ctx, "imported files added in storage", "account_id", acct.ID, "count", imported)
		if im.wake != nil {
			im.wake()
		}
	}
	return nil
}

// ForgetAccountFiles removes the library entries of every original stored in
// the account (its folder was deleted, or access to it was lost), without
// contacting the provider. Uploads only assigned to it stay queued and the
// worker moves them to an active account.
func (im *Importer) ForgetAccountFiles(ctx context.Context, acct provider.LinkedAccount) error {
	n := 0
	for {
		rows, err := im.s.q.ListStoredMediaForAccount(ctx, &acct.ID)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			if err := im.s.remove(ctx, row, false); err != nil {
				return err
			}
			n++
		}
	}
	if n > 0 {
		im.s.log.InfoContext(ctx, "forgot all media of storage account", "account_id", acct.ID, "count", n)
	}
	return nil
}

// forget removes the items of a deleted file: by id when the provider
// reports one (OneDrive), else by path, including everything under a deleted
// folder (Dropbox).
func (im *Importer) forget(ctx context.Context, acct provider.LinkedAccount, c provider.Change) error {
	var rows []dbq.Media
	if c.RemoteID != "" {
		row, err := im.s.q.GetMediaByRemoteID(ctx, dbq.GetMediaByRemoteIDParams{ProviderAccountID: &acct.ID, ProviderFileID: &c.RemoteID})
		if err == nil {
			rows = append(rows, row)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	} else {
		var err error
		if rows, err = im.s.q.ListMediaUnderRemotePath(ctx, dbq.ListMediaUnderRemotePathParams{AccountID: &acct.ID, Path: c.Path}); err != nil {
			return err
		}
	}
	p := cmp.Or(c.Path, c.RemoteID)
	for _, row := range rows {
		if err := im.s.remove(ctx, row, false); err != nil {
			return err
		}
		im.s.log.InfoContext(ctx, "forgot media deleted in storage", "media_id", row.ID, "path", p)
	}
	return nil
}

// importFile reports whether a new item was created.
func (im *Importer) importFile(ctx context.Context, acct provider.LinkedAccount, c provider.Change) (bool, error) {
	name := path.Base(c.Path)
	if c.RemoteID == "" || c.Size == 0 {
		return false, nil
	}
	if _, isMedia := DetectMIME(nil, name); !isMedia {
		return false, nil // judged by extension; the content is checked after download
	}

	existing, err := im.s.q.GetMediaByRemoteID(ctx, dbq.GetMediaByRemoteIDParams{ProviderAccountID: &acct.ID, ProviderFileID: &c.RemoteID})
	switch {
	case err == nil && existing.SizeBytes == c.Size:
		return false, nil // already in the library (an upload of ours, or unchanged)
	case err == nil:
		// Replaced with different content: re-import it as a new item.
		if err := im.s.remove(ctx, existing, false); err != nil {
			return false, err
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return false, err
	}

	// Our own upload, between storing the file and recording its id: it is
	// named after its media id.
	if id, err := uuid.Parse(strings.TrimSuffix(name, path.Ext(name))); err == nil {
		if _, err := im.s.q.GetMedia(ctx, id); err == nil {
			return false, nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
	}

	sp, err := im.s.providers.For(acct.Account)
	if err != nil {
		return false, nil
	}
	dl, ok := sp.(provider.Downloader)
	if !ok {
		return false, nil // provider cannot hand files back yet
	}
	body, err := dl.Download(ctx, acct.Account, c.RemoteID)
	if errors.Is(err, provider.ErrNotFound) {
		return false, nil // gone again already
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = body.Close() }()

	st, err := im.s.stage(ctx, name, body)
	if errors.Is(err, ErrUnsupported) || errors.Is(err, ErrEmpty) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	remotePath := c.Path
	_, err = im.s.q.InsertImportedMedia(ctx, dbq.InsertImportedMediaParams{
		ID:                st.id,
		UserID:            acct.UserID,
		OriginalFilename:  st.filename,
		MimeType:          st.mimeType,
		SizeBytes:         st.size,
		TakenAt:           im.s.now(), // replaced by the capture date once processed
		Sha256:            st.sum,
		StagingKey:        &st.key,
		ProviderAccountID: &acct.ID,
		ProviderFileID:    &c.RemoteID,
		ProviderPath:      &remotePath,
	})
	if err != nil {
		_ = im.s.blobs.Delete(context.WithoutCancel(ctx), st.key)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil // the library already has this content
		}
		return false, err
	}
	return true, nil
}
