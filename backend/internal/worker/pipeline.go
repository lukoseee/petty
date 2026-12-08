package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"petty/internal/blobstore"
	"petty/internal/db/dbq"
	"petty/internal/media"
	"petty/internal/provider"
)

// Pipeline processes one media item:
//
//  1. extract metadata (EXIF / ffprobe)
//  2. render thumb_400 and preview_1600
//  3. upload the original to the first linked account with room
//  4. mark ready, then delete the staged file
//
// Duplicates never get here: Ingest hashes each upload and the unique
// sha256 index rejects repeated content before a job exists.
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

	if m.StagingKey == nil {
		// Only possible after a successful upload (staging is cleared last).
		if m.ProviderFileID != nil {
			return p.markReady(ctx, m)
		}
		return Permanent(errors.New("staged upload is missing"))
	}
	var candidates []provider.LinkedAccount
	if needsUpload(m) {
		if candidates, err = p.uploadCandidates(ctx, m); err != nil {
			return err
		}
		if len(candidates) == 0 {
			return ErrWaitForAccount
		}
	}
	path, cleanup, err := p.localFile(ctx, *m.StagingKey)
	if errors.Is(err, blobstore.ErrNotFound) {
		if m.ProviderFileID != nil {
			return p.markReady(ctx, m)
		}
		return Permanent(errors.New("staged upload is missing"))
	}
	if err != nil {
		return err
	}
	defer cleanup()

	// 1. Metadata.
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

	// 2. Derivatives that do not exist yet.
	if err := p.derivatives(ctx, m, path, md); err != nil {
		if isForeignKeyViolation(err) {
			return p.cleanupDeleted(ctx, m, nil)
		}
		return fmt.Errorf("derivatives: %w", err)
	}

	// 3. Upload the original (skipped if a previous run already did).
	if needsUpload(m) {
		if err := p.uploadOriginal(ctx, &m, candidates); err != nil {
			return err
		}
	}

	// 4. Ready, then remove the staged copy.
	return p.markReady(ctx, m)
}

// needsUpload reports whether the original still has to be stored. A file id
// without an account means its account was unlinked mid-run.
func needsUpload(m dbq.Media) bool {
	return m.ProviderFileID == nil || m.ProviderAccountID == nil
}

// uploadCandidates returns the active accounts to try, in fill order, with the
// account the item is already assigned to first.
func (p *Pipeline) uploadCandidates(ctx context.Context, m dbq.Media) ([]provider.LinkedAccount, error) {
	accounts, err := p.accounts.ListActive(ctx, m.UserID)
	if err != nil || m.ProviderAccountID == nil {
		return accounts, err
	}
	i := slices.IndexFunc(accounts, func(a provider.LinkedAccount) bool { return a.ID == *m.ProviderAccountID })
	if i > 0 {
		assigned := accounts[i]
		copy(accounts[1:i+1], accounts[:i])
		accounts[0] = assigned
	}
	return accounts, nil
}

// uploadOriginal stores the original in the first candidate with room. Full
// accounts and ones that lost access are skipped; any other error is returned
// for a normal retry, so an outage does not spill files onto other accounts.
func (p *Pipeline) uploadOriginal(ctx context.Context, m *dbq.Media, candidates []provider.LinkedAccount) error {
	full := false
	for _, acct := range candidates {
		sp, err := p.providers.For(acct.Account)
		if err != nil {
			p.log.Warn("skipping account without adapter", "err", err, "account_id", acct.ID)
			continue
		}
		// Cheap check to avoid transferring a file that cannot fit. A failed
		// lookup or unknown limit falls through: the upload has the final say.
		usage, err := p.accounts.Quota(ctx, sp, acct.Account)
		used, total := usage.Used, usage.Total
		switch {
		case errors.Is(err, provider.ErrNeedsReauth):
			p.markNeedsReauth(ctx, acct.ID)
			continue
		case err == nil && total > 0 && total-used < m.SizeBytes:
			full = true
			continue
		}
		// Record the choice first, so a retry after a crash tries this account
		// again and finds the file instead of leaving a copy here and uploading
		// another elsewhere.
		if m.ProviderAccountID == nil || *m.ProviderAccountID != acct.ID {
			err := p.q.SetMediaTarget(ctx, dbq.SetMediaTargetParams{ID: m.ID, ProviderAccountID: &acct.ID})
			if isForeignKeyViolation(err) {
				continue // unlinked meanwhile
			}
			if err != nil {
				return err
			}
			m.ProviderAccountID = &acct.ID
		}
		remoteID, err := p.upload(ctx, *m, acct, sp)
		switch {
		case errors.Is(err, provider.ErrInsufficientSpace), errors.Is(err, provider.ErrFolderTrashed):
			// A folder in the trash takes nothing until restored: like full.
			full = true
			continue
		case errors.Is(err, provider.ErrNeedsReauth):
			p.markNeedsReauth(ctx, acct.ID)
			continue
		case err != nil:
			return err
		}
		path := RemotePath(*m)
		if err := p.q.SetMediaRemote(ctx, dbq.SetMediaRemoteParams{ID: m.ID, ProviderAccountID: &acct.ID, ProviderFileID: &remoteID, ProviderPath: &path}); err != nil {
			return err
		}
		m.ProviderFileID = &remoteID
		return nil
	}
	if full {
		return ErrNoSpace
	}
	return ErrWaitForAccount
}

func (p *Pipeline) markNeedsReauth(ctx context.Context, accountID uuid.UUID) {
	if err := p.accounts.MarkNeedsReauth(context.WithoutCancel(ctx), accountID); err != nil {
		p.log.Error("mark needs_reauth", "err", err, "account_id", accountID)
	}
}

// RemotePath stores originals at the root of the app folder.
func RemotePath(m dbq.Media) string {
	return "/" + m.ID.String() + media.Extension(m.OriginalFilename, m.MimeType)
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

func (p *Pipeline) markReady(ctx context.Context, m dbq.Media) error {
	n, err := p.q.MarkMediaReady(ctx, m.ID)
	if err != nil {
		return err
	}
	if n == 0 {
		// Either the user deleted the item while we worked, or the reaper
		// handed it to another worker. Only clean up in the first case.
		if _, err := p.q.GetMedia(ctx, m.ID); errors.Is(err, pgx.ErrNoRows) {
			return p.cleanupDeleted(ctx, m, m.ProviderFileID)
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
func (p *Pipeline) cleanupDeleted(ctx context.Context, m dbq.Media, remoteID *string) error {
	ctx = context.WithoutCancel(ctx)
	p.log.Info("item deleted during processing; cleaning up", "media_id", m.ID)
	if remoteID != nil && m.ProviderAccountID != nil {
		p.deleteOrphanedRemote(ctx, m, *remoteID)
	}
	for _, k := range media.DerivativeKinds {
		_ = p.blobs.Delete(ctx, media.DerivativeKey(m.ID, k))
	}
	if m.StagingKey != nil {
		_ = p.blobs.Delete(ctx, *m.StagingKey)
	}
	return nil
}

// deleteOrphanedRemote deletes the remote copy, unless its account was unlinked.
func (p *Pipeline) deleteOrphanedRemote(ctx context.Context, m dbq.Media, remoteID string) {
	acct, err := p.accounts.Get(ctx, *m.ProviderAccountID)
	if errors.Is(err, provider.ErrNotLinked) {
		p.log.Info("leaving remote file after account unlink", "media_id", m.ID)
		return
	}
	if err != nil {
		p.log.Warn("check account before deleting orphaned remote file", "err", err, "media_id", m.ID)
		return
	}
	sp, err := p.providers.For(acct.Account)
	if err == nil {
		err = sp.Delete(ctx, acct.Account, remoteID)
	}
	if err != nil {
		p.log.Warn("delete orphaned remote file", "err", err, "media_id", m.ID)
	}
}

// ExpireLoginSessions removes session rows past the cookie lifetime. The
// reaper calls this; login already ignores an expired row before the delete.
func (p *Pipeline) ExpireLoginSessions(ctx context.Context) {
	if err := p.q.DeleteExpiredLoginSessions(ctx); err != nil && ctx.Err() == nil {
		p.log.Warn("delete expired login sessions", "err", err)
	}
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
	f, err := os.CreateTemp("", "petty-*")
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

func isForeignKeyViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23503"
}
