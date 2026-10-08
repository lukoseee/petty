package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"unicloud/internal/blobstore"
	"unicloud/internal/db/dbq"
	"unicloud/internal/media"
	"unicloud/internal/provider"
)

// Pipeline processes one media item:
//
//  1. hash the staged file; drop it if it duplicates another item
//  2. extract metadata (EXIF / ffprobe)
//  3. render thumb_400 and preview_1600
//  4. upload the original to the user's storage
//  5. mark ready, then delete the staged file
//
// Every step checks what is already done, so a job that crashed half-way
// (or runs twice) converges to the same result.
type Pipeline struct {
	log       *slog.Logger
	q         *dbq.Queries
	blobs     blobstore.BlobStore
	accounts  *provider.Accounts
	providers provider.Registry
	proc      *media.Processor
}

var _ Handler = (*Pipeline)(nil)

func NewPipeline(log *slog.Logger, q *dbq.Queries, blobs blobstore.BlobStore, accounts *provider.Accounts, providers provider.Registry, proc *media.Processor) *Pipeline {
	return &Pipeline{log: log, q: q, blobs: blobs, accounts: accounts, providers: providers, proc: proc}
}

func (p *Pipeline) Process(ctx context.Context, job Job) error {
	m, err := p.q.GetMedia(ctx, job.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // deleted by the user meanwhile
	}
	if err != nil {
		return err
	}

	acct, err := p.accounts.Current(ctx)
	if errors.Is(err, provider.ErrNotLinked) {
		return ErrWaitForAccount
	}
	if err != nil {
		return err
	}
	if acct.Status != provider.StatusActive {
		return ErrWaitForAccount
	}
	sp, err := p.providers.For(acct.Account)
	if err != nil {
		return Permanent(err)
	}

	if m.StagingKey == nil {
		// Only possible after a successful upload (staging is cleared last).
		if m.ProviderFileID != nil {
			return p.markReady(ctx, m, acct, sp)
		}
		return Permanent(errors.New("staged upload is missing"))
	}
	path, cleanup, err := p.localFile(ctx, *m.StagingKey)
	if errors.Is(err, blobstore.ErrNotFound) {
		if m.ProviderFileID != nil {
			return p.markReady(ctx, m, acct, sp)
		}
		return Permanent(errors.New("staged upload is missing"))
	}
	if err != nil {
		return err
	}
	defer cleanup()

	// 1. Hash + duplicate check (uploads are also deduplicated at ingest;
	// this is the safety net).
	sum, err := sha256File(path)
	if err != nil {
		return err
	}
	switch {
	case m.Sha256 == nil:
		if err := p.q.SetMediaSHA256(ctx, dbq.SetMediaSHA256Params{ID: m.ID, Sha256: sum}); err != nil {
			if isUniqueViolation(err) {
				return p.dropDuplicate(ctx, m)
			}
			return err
		}
		m.Sha256 = sum
	case !bytes.Equal(m.Sha256, sum):
		return Permanent(errors.New("staged file does not match the uploaded content hash"))
	}
	if _, err := p.q.FindDuplicate(ctx, dbq.FindDuplicateParams{Sha256: sum, ID: m.ID}); err == nil {
		return p.dropDuplicate(ctx, m)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}

	// 2. Metadata.
	md, err := p.proc.Extract(ctx, path, m.MimeType)
	if err != nil {
		return fmt.Errorf("extract metadata: %w", err)
	}
	if md.TakenAt != nil {
		m.TakenAt = *md.TakenAt
	}
	w, h := int32(md.Width), int32(md.Height) //nolint:gosec // image dimensions
	m.Width, m.Height, m.DurationMs = &w, &h, md.DurationMs
	if err := p.q.UpdateMediaMetadata(ctx, dbq.UpdateMediaMetadataParams{
		ID: m.ID, Width: m.Width, Height: m.Height, DurationMs: m.DurationMs, TakenAt: m.TakenAt,
	}); err != nil {
		return err
	}

	// 3. Derivatives that do not exist yet.
	if err := p.derivatives(ctx, m, path, md); err != nil {
		if isForeignKeyViolation(err) {
			return p.cleanupDeleted(ctx, m, nil, acct, sp)
		}
		return fmt.Errorf("derivatives: %w", err)
	}

	// 4. Upload the original (skipped if a previous run already did).
	if m.ProviderFileID == nil || m.ProviderAccountID == nil || *m.ProviderAccountID != acct.ID {
		remoteID, err := p.upload(ctx, m, acct, sp)
		if err != nil {
			if errors.Is(err, provider.ErrNeedsReauth) {
				if merr := p.accounts.MarkNeedsReauth(context.WithoutCancel(ctx), acct.ID); merr != nil {
					p.log.Error("mark needs_reauth", "err", merr)
				}
			}
			return err
		}
		if err := p.q.SetMediaRemote(ctx, dbq.SetMediaRemoteParams{ID: m.ID, ProviderAccountID: &acct.ID, ProviderFileID: &remoteID}); err != nil {
			return err
		}
		m.ProviderFileID, m.ProviderAccountID = &remoteID, &acct.ID
	}

	// 5. Ready, then remove the staged copy.
	return p.markReady(ctx, m, acct, sp)
}

// RemotePath is where an original is stored inside the app folder.
func RemotePath(m dbq.Media) string {
	t := m.TakenAt.UTC()
	return fmt.Sprintf("/media/%04d/%02d/%s%s", t.Year(), int(t.Month()), m.ID, media.Extension(m.OriginalFilename, m.MimeType))
}

func (p *Pipeline) upload(ctx context.Context, m dbq.Media, acct provider.LinkedAccount, sp provider.StorageProvider) (string, error) {
	rc, err := p.blobs.Get(ctx, *m.StagingKey)
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	return sp.Upload(ctx, acct.Account, RemotePath(m), rc, m.SizeBytes)
}

func (p *Pipeline) derivatives(ctx context.Context, m dbq.Media, path string, md media.Metadata) error {
	existing, err := p.q.ListDerivatives(ctx, m.ID)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, d := range existing {
		if rc, err := p.blobs.Get(ctx, d.BlobKey); err == nil {
			_ = rc.Close()
			have[d.Kind] = true
		}
	}
	var todo []string
	for _, k := range media.DerivativeKinds {
		if !have[k] {
			todo = append(todo, k)
		}
	}
	if len(todo) == 0 {
		return nil
	}

	src, err := p.proc.Source(ctx, path, m.MimeType, md)
	if err != nil {
		return err
	}
	for _, kind := range todo {
		data, w, h, err := media.Render(src, kind)
		if err != nil {
			return err
		}
		key := media.DerivativeKey(m.ID, kind)
		if _, err := p.blobs.Put(ctx, key, bytes.NewReader(data)); err != nil {
			return err
		}
		if err := p.q.UpsertDerivative(ctx, dbq.UpsertDerivativeParams{
			MediaID: m.ID, Kind: kind, BlobKey: key, Width: int32(w), Height: int32(h), //nolint:gosec // image dimensions
		}); err != nil {
			_ = p.blobs.Delete(context.WithoutCancel(ctx), key)
			return err
		}
	}
	return nil
}

func (p *Pipeline) markReady(ctx context.Context, m dbq.Media, acct provider.LinkedAccount, sp provider.StorageProvider) error {
	n, err := p.q.MarkMediaReady(ctx, m.ID)
	if err != nil {
		return err
	}
	if n == 0 {
		// Either the user deleted the item while we worked, or the reaper
		// handed it to another worker. Only clean up in the first case.
		if _, err := p.q.GetMedia(ctx, m.ID); errors.Is(err, pgx.ErrNoRows) {
			return p.cleanupDeleted(ctx, m, m.ProviderFileID, acct, sp)
		}
		return nil
	}
	if m.StagingKey != nil {
		if err := p.blobs.Delete(ctx, *m.StagingKey); err != nil {
			// The item is ready; housekeeping retries the cleanup later.
			p.log.Warn("delete staging file", "err", err, "media_id", m.ID)
			return nil
		}
		if err := p.q.ClearStagingKey(ctx, m.ID); err != nil {
			p.log.Warn("clear staging key", "err", err, "media_id", m.ID)
		}
	}
	return nil
}

// cleanupDeleted removes everything this run created for an item that was
// deleted while it was being processed (its rows are already gone, so the
// keys this run used are recomputed).
func (p *Pipeline) cleanupDeleted(ctx context.Context, m dbq.Media, remoteID *string, acct provider.LinkedAccount, sp provider.StorageProvider) error {
	ctx = context.WithoutCancel(ctx)
	p.log.Info("item deleted during processing; cleaning up", "media_id", m.ID)
	if remoteID != nil {
		if err := sp.Delete(ctx, acct.Account, *remoteID); err != nil {
			p.log.Warn("delete orphaned remote file", "err", err, "media_id", m.ID)
		}
	}
	for _, k := range media.DerivativeKinds {
		_ = p.blobs.Delete(ctx, media.DerivativeKey(m.ID, k))
	}
	if m.StagingKey != nil {
		_ = p.blobs.Delete(ctx, *m.StagingKey)
	}
	return nil
}

// dropDuplicate deletes an item whose content is already in the library.
func (p *Pipeline) dropDuplicate(ctx context.Context, m dbq.Media) error {
	p.log.Info("duplicate upload removed", "media_id", m.ID)
	derivs, err := p.q.ListDerivatives(ctx, m.ID)
	if err != nil {
		return err
	}
	if err := p.q.DeleteMedia(ctx, m.ID); err != nil {
		return err
	}
	for _, d := range derivs {
		_ = p.blobs.Delete(ctx, d.BlobKey)
	}
	if m.StagingKey != nil {
		_ = p.blobs.Delete(ctx, *m.StagingKey)
	}
	return nil
}

// CleanupStaging removes staged files left behind by items that became
// ready (e.g. a crash between marking ready and deleting the file).
func (p *Pipeline) CleanupStaging(ctx context.Context) {
	rows, err := p.q.ListReadyWithStaging(ctx)
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("list leftover staging files", "err", err)
		}
		return
	}
	for _, r := range rows {
		if r.StagingKey == nil {
			continue
		}
		if err := p.blobs.Delete(ctx, *r.StagingKey); err != nil {
			p.log.Warn("delete leftover staging file", "err", err, "media_id", r.ID)
			continue
		}
		_ = p.q.ClearStagingKey(ctx, r.ID)
	}
}

// localFile returns a filesystem path for a blob (ffmpeg needs one). For
// non-local stores the blob is copied to a temp file.
func (p *Pipeline) localFile(ctx context.Context, key string) (string, func(), error) {
	if lp, ok := p.blobs.(blobstore.LocalPather); ok {
		path, err := lp.LocalPath(key)
		if err != nil {
			return "", nil, err
		}
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return "", nil, blobstore.ErrNotFound
		} else if err != nil {
			return "", nil, err
		}
		return path, func() {}, nil
	}
	rc, err := p.blobs.Get(ctx, key)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = rc.Close() }()
	f, err := os.CreateTemp("", "unicloud-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.Remove(f.Name()) }
	if _, err := io.Copy(f, rc); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return f.Name(), cleanup, nil
}

func sha256File(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

func isForeignKeyViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23503"
}
