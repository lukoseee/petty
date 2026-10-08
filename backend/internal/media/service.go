// Package media is the photo/video library domain: ingesting uploads,
// listing, deleting, and resolving thumbnails and originals. Every method
// takes the acting user's id and scopes all queries by it.
package media

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"unicloud/internal/blobstore"
	"unicloud/internal/db/dbq"
	"unicloud/internal/provider"
)

// Statuses (media.status).
const (
	StatusPending    = "pending"
	StatusProcessing = "processing"
	StatusReady      = "ready"
	StatusFailed     = "failed"
)

var (
	ErrNotFound    = errors.New("media: not found")
	ErrUnsupported = errors.New("media: not a supported photo or video")
	ErrEmpty       = errors.New("media: empty file")
	ErrNotReady    = errors.New("media: original not uploaded yet")
	ErrNotFailed   = errors.New("media: item is not in the failed state")
	// ErrOriginalUnavailable means the original lives in a storage account
	// that is no longer linked.
	ErrOriginalUnavailable = errors.New("media: original unavailable (storage account unlinked)")
	ErrBadCursor           = errors.New("media: invalid cursor")
)

// Item is a media row plus derived flags.
type Item struct {
	dbq.Media
	HasThumbnail bool
}

// Service implements the library operations.
type Service struct {
	log       *slog.Logger
	q         *dbq.Queries
	blobs     blobstore.BlobStore
	accounts  *provider.Accounts
	providers provider.Registry
	now       func() time.Time
}

func NewService(log *slog.Logger, q *dbq.Queries, blobs blobstore.BlobStore, accounts *provider.Accounts, providers provider.Registry) *Service {
	return &Service{log: log, q: q, blobs: blobs, accounts: accounts, providers: providers, now: time.Now}
}

// StagingKey is where an upload waits until the worker has stored it remotely.
func StagingKey(userID, mediaID uuid.UUID) string {
	return "staging/" + userID.String() + "/" + mediaID.String()
}

// DerivativeKey is where a generated thumbnail/preview is stored.
func DerivativeKey(userID, mediaID uuid.UUID, kind string) string {
	return "thumbs/" + userID.String() + "/" + mediaID.String() + "/" + kind + ".jpg"
}

// Ingest streams an uploaded file to staging while hashing it and inserts
// the pending media row. If the user already has a file with the same
// content, the staged copy is discarded and the existing item is returned
// with duplicate=true. The file is durable on disk before the row exists, so
// an accepted upload is never lost.
func (s *Service) Ingest(ctx context.Context, userID uuid.UUID, filename string, r io.Reader) (item Item, duplicate bool, err error) {
	filename = SanitizeFilename(filename)
	br := bufio.NewReaderSize(r, 64<<10)
	head, err := br.Peek(512)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return Item{}, false, err
	}
	if len(head) == 0 {
		return Item{}, false, ErrEmpty
	}
	mimeType, ok := DetectMIME(head, filename)
	if !ok {
		return Item{}, false, fmt.Errorf("%w: %s (%s)", ErrUnsupported, filename, mimeType)
	}

	id, err := uuid.NewV7()
	if err != nil {
		return Item{}, false, err
	}
	key := StagingKey(userID, id)
	h := sha256.New()
	size, err := s.blobs.Put(ctx, key, io.TeeReader(br, h))
	if err != nil {
		_ = s.blobs.Delete(context.WithoutCancel(ctx), key)
		return Item{}, false, err
	}
	sum := h.Sum(nil)

	row, err := s.q.InsertMedia(ctx, dbq.InsertMediaParams{
		ID:               id,
		UserID:           userID,
		OriginalFilename: filename,
		MimeType:         mimeType,
		SizeBytes:        size,
		TakenAt:          s.now(), // replaced by the capture date once processed
		Sha256:           sum,
		StagingKey:       &key,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Same content already in the library (ON CONFLICT DO NOTHING).
		_ = s.blobs.Delete(context.WithoutCancel(ctx), key)
		existing, err := s.q.GetMediaByUserSHA256(ctx, dbq.GetMediaByUserSHA256Params{UserID: userID, Sha256: sum})
		if err != nil {
			return Item{}, false, err
		}
		return Item{Media: existing.Media, HasThumbnail: existing.HasThumbnail}, true, nil
	}
	if err != nil {
		_ = s.blobs.Delete(context.WithoutCancel(ctx), key)
		return Item{}, false, err
	}
	return Item{Media: row}, false, nil
}

// Page is one page of the library.
type Page struct {
	Items      []Item
	NextCursor string
}

// List returns the user's media, newest capture date first.
func (s *Service) List(ctx context.Context, userID uuid.UUID, cursor string, limit int) (Page, error) {
	p := dbq.ListMediaParams{UserID: userID, RowLimit: int32(min(max(limit, 1), 500)) + 1} //nolint:gosec // bounded above
	if cursor != "" {
		t, id, err := decodeCursor(cursor)
		if err != nil {
			return Page{}, err
		}
		p.CursorTakenAt, p.CursorID = &t, &id
	}
	rows, err := s.q.ListMedia(ctx, p)
	if err != nil {
		return Page{}, err
	}
	var page Page
	if len(rows) == int(p.RowLimit) {
		rows = rows[:len(rows)-1]
		last := rows[len(rows)-1].Media
		page.NextCursor = encodeCursor(last.TakenAt, last.ID)
	}
	page.Items = make([]Item, len(rows))
	for i, r := range rows {
		page.Items[i] = Item{Media: r.Media, HasThumbnail: r.HasThumbnail}
	}
	return page, nil
}

func encodeCursor(t time.Time, id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(t.UTC().Format(time.RFC3339Nano) + "|" + id.String()))
}

func decodeCursor(c string) (time.Time, uuid.UUID, error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, uuid.Nil, ErrBadCursor
	}
	ts, idStr, ok := strings.Cut(string(raw), "|")
	if !ok {
		return time.Time{}, uuid.Nil, ErrBadCursor
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return time.Time{}, uuid.Nil, ErrBadCursor
	}
	id, err := uuid.Parse(idStr)
	if err != nil {
		return time.Time{}, uuid.Nil, ErrBadCursor
	}
	return t, id, nil
}

// Get returns one of the user's items.
func (s *Service) Get(ctx context.Context, userID, id uuid.UUID) (Item, error) {
	row, err := s.q.GetMediaForUser(ctx, dbq.GetMediaForUserParams{ID: id, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	if err != nil {
		return Item{}, err
	}
	return Item{Media: row.Media, HasThumbnail: row.HasThumbnail}, nil
}

// Retry re-queues a failed item.
func (s *Service) Retry(ctx context.Context, userID, id uuid.UUID) (Item, error) {
	_, err := s.q.RetryFailedMedia(ctx, dbq.RetryFailedMediaParams{ID: id, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		if _, gerr := s.Get(ctx, userID, id); gerr != nil {
			return Item{}, gerr
		}
		return Item{}, ErrNotFailed
	}
	if err != nil {
		return Item{}, err
	}
	return s.Get(ctx, userID, id)
}

// Thumbnail opens a derivative of one of the user's items.
func (s *Service) Thumbnail(ctx context.Context, userID, id uuid.UUID, kind string) (io.ReadCloser, error) {
	d, err := s.q.GetDerivativeForUser(ctx, dbq.GetDerivativeForUserParams{MediaID: id, UserID: userID, Kind: kind})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rc, err := s.blobs.Get(ctx, d.BlobKey)
	if errors.Is(err, blobstore.ErrNotFound) {
		return nil, ErrNotFound
	}
	return rc, err
}

// remote resolves the account and adapter holding an item's original.
func (s *Service) remote(ctx context.Context, m dbq.Media) (provider.LinkedAccount, provider.StorageProvider, error) {
	if m.ProviderAccountID == nil {
		return provider.LinkedAccount{}, nil, ErrOriginalUnavailable
	}
	acct, err := s.accounts.ForUser(ctx, m.UserID)
	if errors.Is(err, provider.ErrNotLinked) || (err == nil && acct.ID != *m.ProviderAccountID) {
		return provider.LinkedAccount{}, nil, ErrOriginalUnavailable
	}
	if err != nil {
		return provider.LinkedAccount{}, nil, err
	}
	if acct.Status != provider.StatusActive {
		return provider.LinkedAccount{}, nil, provider.ErrNeedsReauth
	}
	sp, err := s.providers.For(acct.Account)
	return acct, sp, err
}

// OriginalURL returns a short-lived direct link to the original.
func (s *Service) OriginalURL(ctx context.Context, userID, id uuid.UUID) (string, time.Time, error) {
	item, err := s.Get(ctx, userID, id)
	if err != nil {
		return "", time.Time{}, err
	}
	if item.ProviderFileID == nil {
		return "", time.Time{}, ErrNotReady
	}
	acct, sp, err := s.remote(ctx, item.Media)
	if err != nil {
		return "", time.Time{}, err
	}
	url, exp, err := sp.TemporaryURL(ctx, acct.Account, *item.ProviderFileID)
	if errors.Is(err, provider.ErrNeedsReauth) {
		s.markNeedsReauth(ctx, acct.ID)
	}
	return url, exp, err
}

// Delete removes the original from the provider, then the rows and local blobs.
// If the remote delete fails the item is kept, so nothing is orphaned silently.
func (s *Service) Delete(ctx context.Context, userID, id uuid.UUID) error {
	item, err := s.Get(ctx, userID, id)
	if err != nil {
		return err
	}
	if item.ProviderFileID != nil {
		acct, sp, err := s.remote(ctx, item.Media)
		switch {
		case errors.Is(err, ErrOriginalUnavailable):
			// The account was unlinked; the file stays in the user's own
			// storage and we only forget about it.
			s.log.InfoContext(ctx, "deleting media whose account is unlinked; remote file left in place", "media_id", id)
		case err != nil:
			return err
		default:
			if err := sp.Delete(ctx, acct.Account, *item.ProviderFileID); err != nil {
				if errors.Is(err, provider.ErrNeedsReauth) {
					s.markNeedsReauth(ctx, acct.ID)
				}
				return err
			}
		}
	}

	derivs, err := s.q.ListDerivatives(ctx, id)
	if err != nil {
		return err
	}
	deleted, err := s.q.DeleteMediaForUser(ctx, dbq.DeleteMediaForUserParams{ID: id, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // deleted concurrently
	}
	if err != nil {
		return err
	}
	// Blob cleanup is best effort after the rows are gone.
	bctx := context.WithoutCancel(ctx)
	for _, d := range derivs {
		if err := s.blobs.Delete(bctx, d.BlobKey); err != nil {
			s.log.WarnContext(ctx, "delete derivative blob", "key", d.BlobKey, "err", err)
		}
	}
	if deleted.StagingKey != nil {
		if err := s.blobs.Delete(bctx, *deleted.StagingKey); err != nil {
			s.log.WarnContext(ctx, "delete staging blob", "key", *deleted.StagingKey, "err", err)
		}
	}
	return nil
}

func (s *Service) markNeedsReauth(ctx context.Context, accountID uuid.UUID) {
	if err := s.accounts.MarkNeedsReauth(context.WithoutCancel(ctx), accountID); err != nil {
		s.log.ErrorContext(ctx, "mark account needs_reauth", "err", err, "account_id", accountID)
	}
}
