// Package media is the photo/video library domain: ingesting uploads,
// listing, deleting, and resolving thumbnails and originals. Petty is
// single-user for now, so there is one library.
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
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"petty/internal/blobstore"
	"petty/internal/db/dbq"
	"petty/internal/provider"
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
	ErrNotFailed   = errors.New("media: item is not failed or waiting for space")
	// ErrStorageFull means no linked account has room for the file.
	ErrStorageFull = errors.New("media: no linked account has room")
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
	// admit makes "read queued bytes, pick an account, insert" atomic, so
	// parallel uploads cannot all claim the same free space.
	admit sync.Mutex
}

func NewService(log *slog.Logger, q *dbq.Queries, blobs blobstore.BlobStore, accounts *provider.Accounts, providers provider.Registry) *Service {
	return &Service{log: log, q: q, blobs: blobs, accounts: accounts, providers: providers, now: time.Now}
}

// StagingKey is where an upload waits until the worker has stored it remotely.
func StagingKey(mediaID uuid.UUID) string {
	return "staging/" + mediaID.String()
}

// DerivativeKey is where a generated thumbnail/preview is stored.
func DerivativeKey(mediaID uuid.UUID, kind string) string {
	return "thumbs/" + mediaID.String() + "/" + kind + ".jpg"
}

// Ingest streams an uploaded file to staging while hashing it and inserts
// the pending media row, assigned to the first linked account with room. If
// the library already has a file with the same content, the staged copy is
// discarded and the existing item is returned with duplicate=true. If no
// account has room, the staged copy is discarded and ErrStorageFull returned.
// The file is durable on disk before the row exists, so an accepted upload is
// never lost.
func (s *Service) Ingest(ctx context.Context, userID, filename string, r io.Reader) (item Item, duplicate bool, err error) {
	st, err := s.stage(ctx, filename, r)
	if err != nil {
		return Item{}, false, err
	}
	id, filename, mimeType, key, size, sum := st.id, st.filename, st.mimeType, st.key, st.size, st.sum

	// A duplicate needs no space, so check for it before checking for room.
	existing, err := s.q.GetMediaBySHA256(ctx, dbq.GetMediaBySHA256Params{UserID: userID, Sha256: sum})
	if err == nil {
		_ = s.blobs.Delete(context.WithoutCancel(ctx), key)
		return Item{Media: existing.Media, HasThumbnail: existing.HasThumbnail}, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		_ = s.blobs.Delete(context.WithoutCancel(ctx), key)
		return Item{}, false, err
	}

	row, err := s.insertAdmitted(ctx, dbq.InsertMediaParams{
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
		// Same content inserted concurrently (ON CONFLICT DO NOTHING).
		_ = s.blobs.Delete(context.WithoutCancel(ctx), key)
		existing, err := s.q.GetMediaBySHA256(ctx, dbq.GetMediaBySHA256Params{UserID: userID, Sha256: sum})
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

// staged is an upload written to staging and hashed, with no row yet.
type staged struct {
	id                      uuid.UUID
	filename, mimeType, key string
	size                    int64
	sum                     []byte
}

// stage checks the content is a photo or video, then streams it to staging
// while hashing it. The caller deletes the staged copy if it does not keep it.
func (s *Service) stage(ctx context.Context, filename string, r io.Reader) (staged, error) {
	filename = SanitizeFilename(filename)
	br := bufio.NewReaderSize(r, 64<<10)
	head, err := br.Peek(512)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return staged{}, err
	}
	if len(head) == 0 {
		return staged{}, ErrEmpty
	}
	mimeType, ok := DetectMIME(head, filename)
	if !ok {
		return staged{}, fmt.Errorf("%w: %s (%s)", ErrUnsupported, filename, mimeType)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return staged{}, err
	}
	key := StagingKey(id)
	h := sha256.New()
	size, err := s.blobs.Put(ctx, key, io.TeeReader(br, h))
	if err != nil {
		_ = s.blobs.Delete(context.WithoutCancel(ctx), key)
		return staged{}, err
	}
	return staged{id: id, filename: filename, mimeType: mimeType, key: key, size: size, sum: h.Sum(nil)}, nil
}

// quotaTimeout bounds one provider's quota lookup during admission.
const quotaTimeout = 5 * time.Second

// accountSpace is how much more one active account can take.
type accountSpace struct {
	id      uuid.UUID
	free    int64
	unknown bool // no usable quota: accept and let the provider have the final say
}

// accountSpaces looks up free space on every active account, in fill order.
// It is empty when no account is active: uploads are then accepted unassigned
// and wait for the user to reconnect.
func (s *Service) accountSpaces(ctx context.Context, userID string) ([]accountSpace, error) {
	accounts, err := s.accounts.ListActive(ctx, userID)
	if err != nil {
		return nil, err
	}
	spaces := make([]accountSpace, 0, len(accounts))
	for _, acct := range accounts {
		sp, err := s.providers.For(acct.Account)
		if err != nil {
			s.log.WarnContext(ctx, "skipping account without adapter", "err", err, "account_id", acct.ID)
			continue
		}
		qctx, cancel := context.WithTimeout(ctx, quotaTimeout)
		usage, err := s.accounts.Quota(qctx, sp, acct.Account)
		used, total := usage.Used, usage.Total
		cancel()
		switch {
		case errors.Is(err, provider.ErrNeedsReauth):
			s.markNeedsReauth(ctx, acct.ID)
		case err != nil:
			s.log.WarnContext(ctx, "quota lookup failed", "err", err, "account_id", acct.ID)
			spaces = append(spaces, accountSpace{id: acct.ID, unknown: true})
		case total <= 0:
			spaces = append(spaces, accountSpace{id: acct.ID, unknown: true})
		default:
			spaces = append(spaces, accountSpace{id: acct.ID, free: total - used})
		}
	}
	return spaces, nil
}

// subtractQueued takes off space promised to files not uploaded yet.
func (s *Service) subtractQueued(ctx context.Context, spaces []accountSpace) error {
	rows, err := s.q.QueuedBytesByAccount(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		for i := range spaces {
			if row.ProviderAccountID != nil && spaces[i].id == *row.ProviderAccountID {
				spaces[i].free -= row.QueuedBytes
			}
		}
	}
	return nil
}

// assign picks the first account the file fits in whole and takes its size
// off that account's free space.
func assign(spaces []accountSpace, size int64) (uuid.UUID, bool) {
	for i := range spaces {
		if spaces[i].unknown {
			return spaces[i].id, true
		}
		if spaces[i].free >= size {
			spaces[i].free -= size
			return spaces[i].id, true
		}
	}
	return uuid.Nil, false
}

// insertAdmitted inserts the row assigned to an account with room.
func (s *Service) insertAdmitted(ctx context.Context, params dbq.InsertMediaParams) (dbq.Media, error) {
	spaces, err := s.accountSpaces(ctx, params.UserID)
	if err != nil {
		return dbq.Media{}, err
	}
	s.admit.Lock()
	defer s.admit.Unlock()
	if len(spaces) > 0 {
		if err := s.subtractQueued(ctx, spaces); err != nil {
			return dbq.Media{}, err
		}
		target, ok := assign(spaces, params.SizeBytes)
		if !ok {
			return dbq.Media{}, ErrStorageFull
		}
		params.ProviderAccountID = &target
	}
	return s.q.InsertMedia(ctx, params)
}

// Fits reports which of the given file sizes would be accepted if uploaded
// now, in order. It is an estimate: Ingest makes the real decision.
func (s *Service) Fits(ctx context.Context, userID string, sizes []int64) ([]bool, error) {
	spaces, err := s.accountSpaces(ctx, userID)
	if err != nil {
		return nil, err
	}
	if err := s.subtractQueued(ctx, spaces); err != nil {
		return nil, err
	}
	fits := make([]bool, len(sizes))
	for i, size := range sizes {
		_, ok := assign(spaces, size)
		fits[i] = ok || len(spaces) == 0
	}
	return fits, nil
}

// Page is one page of the library.
type Page struct {
	Items      []Item
	NextCursor string
}

// List returns the library, newest upload first.
func (s *Service) List(ctx context.Context, userID, cursor string, limit int, providerName string) (Page, error) {
	p := dbq.ListMediaParams{UserID: userID, RowLimit: int32(min(max(limit, 1), 500)) + 1} //nolint:gosec // bounded above
	if providerName != "" {
		p.Provider = &providerName
	}
	if cursor != "" {
		id, err := decodeCursor(cursor)
		if err != nil {
			return Page{}, err
		}
		p.CursorID = &id
	}
	rows, err := s.q.ListMedia(ctx, p)
	if err != nil {
		return Page{}, err
	}
	var page Page
	if len(rows) == int(p.RowLimit) {
		rows = rows[:len(rows)-1]
		last := rows[len(rows)-1].Media
		page.NextCursor = encodeCursor(last.ID)
	}
	page.Items = make([]Item, len(rows))
	for i, r := range rows {
		page.Items[i] = Item{Media: r.Media, HasThumbnail: r.HasThumbnail}
	}
	return page, nil
}

func encodeCursor(id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString(id[:])
}

func decodeCursor(c string) (uuid.UUID, error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return uuid.Nil, ErrBadCursor
	}
	id, err := uuid.FromBytes(raw)
	if err != nil {
		return uuid.Nil, ErrBadCursor
	}
	return id, nil
}

// Get returns one item.
func (s *Service) Get(ctx context.Context, userID string, id uuid.UUID) (Item, error) {
	row, err := s.q.GetMediaWithThumb(ctx, dbq.GetMediaWithThumbParams{ID: id, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	if err != nil {
		return Item{}, err
	}
	return Item{Media: row.Media, HasThumbnail: row.HasThumbnail}, nil
}

// Retry re-queues a failed item, or one waiting for space.
func (s *Service) Retry(ctx context.Context, userID string, id uuid.UUID) (Item, error) {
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

// Thumbnail opens a derivative of an item.
func (s *Service) Thumbnail(ctx context.Context, userID string, id uuid.UUID, kind string) (io.ReadCloser, error) {
	if _, err := s.Get(ctx, userID, id); err != nil {
		return nil, err
	}
	d, err := s.q.GetDerivative(ctx, dbq.GetDerivativeParams{MediaID: id, Kind: kind})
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
	acct, err := s.accounts.Get(ctx, *m.ProviderAccountID)
	if errors.Is(err, provider.ErrNotLinked) {
		return provider.LinkedAccount{}, nil, ErrOriginalUnavailable
	}
	if err != nil {
		return provider.LinkedAccount{}, nil, err
	}
	if acct.UserID != m.UserID {
		return provider.LinkedAccount{}, nil, ErrOriginalUnavailable
	}
	if acct.Status != provider.StatusActive {
		return provider.LinkedAccount{}, nil, provider.ErrNeedsReauth
	}
	sp, err := s.providers.For(acct.Account)
	return acct, sp, err
}

// OriginalURL returns a short-lived direct link to the original.
func (s *Service) OriginalURL(ctx context.Context, userID string, id uuid.UUID) (string, time.Time, error) {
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

// ForgetAll removes the local library without contacting the storage provider.
func (s *Service) ForgetAll(ctx context.Context, userID string) error {
	for {
		rows, err := s.q.ListMediaForUser(ctx, userID)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for _, row := range rows {
			if err := s.remove(ctx, row, false); err != nil {
				return err
			}
		}
	}
}

// OpenOriginal streams the original through the server, for providers that
// have no direct download links (provider.ErrNoDirectLink). rangeHeader is an
// optional HTTP Range value passed on to the provider. The caller closes the
// body.
func (s *Service) OpenOriginal(ctx context.Context, userID string, id uuid.UUID, rangeHeader string) (provider.Content, Item, error) {
	item, err := s.Get(ctx, userID, id)
	if err != nil {
		return provider.Content{}, Item{}, err
	}
	if item.ProviderFileID == nil {
		return provider.Content{}, Item{}, ErrNotReady
	}
	acct, sp, err := s.remote(ctx, item.Media)
	if err != nil {
		return provider.Content{}, Item{}, err
	}
	rd, ok := sp.(provider.RangeDownloader)
	if !ok {
		return provider.Content{}, Item{}, provider.ErrNoDirectLink
	}
	content, err := rd.DownloadRange(ctx, acct.Account, *item.ProviderFileID, rangeHeader)
	if errors.Is(err, provider.ErrNeedsReauth) {
		s.markNeedsReauth(ctx, acct.ID)
	}
	return content, item, err
}

// ForgetUnlinked removes library entries whose original is in an account that
// is no longer linked, without contacting the provider. Uploads that were only
// assigned to that account stay queued and go to another one.
func (s *Service) ForgetUnlinked(ctx context.Context, userID string) error {
	for {
		rows, err := s.q.ListMediaWithUnlinkedAccount(ctx, userID)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for _, row := range rows {
			if err := s.remove(ctx, row, false); err != nil {
				return err
			}
		}
	}
}

// Delete removes the original from the provider, then the rows and local blobs.
// If the remote delete fails the item is kept, so nothing is orphaned silently.
func (s *Service) Delete(ctx context.Context, userID string, id uuid.UUID) error {
	item, err := s.Get(ctx, userID, id)
	if err != nil {
		return err
	}
	return s.remove(ctx, item.Media, true)
}

func (s *Service) remove(ctx context.Context, item dbq.Media, deleteRemote bool) error {
	if deleteRemote && item.ProviderFileID != nil {
		acct, sp, err := s.remote(ctx, item)
		switch {
		case errors.Is(err, ErrOriginalUnavailable):
			// The account was unlinked; the file stays in the owner's
			// storage and we only forget about it.
			s.log.InfoContext(ctx, "deleting media whose account is unlinked; remote file left in place", "media_id", item.ID)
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

	derivs, err := s.q.ListDerivatives(ctx, item.ID)
	if err != nil {
		return err
	}
	deleted, err := s.q.DeleteMediaReturning(ctx, item.ID)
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
