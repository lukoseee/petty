// Package worker processes uploads in the background. The media table is
// the job queue (status = pending/processing); polling and claiming sit
// behind JobSource so a real queue can replace it later.
package worker

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"unicloud/internal/db/dbq"
)

// Job identifies one unit of work: processing one media item.
type Job struct {
	ID       uuid.UUID
	Attempts int // failed attempts so far
}

// JobSource hands out jobs and records their outcome.
type JobSource interface {
	// Claim takes the next runnable job. ok is false when none is available.
	Claim(ctx context.Context) (job Job, ok bool, err error)
	// Heartbeat tells the source the job is still being worked on.
	Heartbeat(ctx context.Context, id uuid.UUID) error
	// Complete acknowledges a finished job.
	Complete(ctx context.Context, id uuid.UUID) error
	// Retry records a failed attempt and schedules the job again at `at`.
	Retry(ctx context.Context, id uuid.UUID, attempts int, at time.Time, errMsg string) error
	// Fail records a final failure; the job will not run again by itself.
	Fail(ctx context.Context, id uuid.UUID, attempts int, errMsg string) error
	// Defer returns the job without counting an attempt (rate limits,
	// missing credentials, shutdown).
	Defer(ctx context.Context, id uuid.UUID, until time.Time) error
	// DeferNoSpace is Defer for a job no linked account has room for.
	DeferNoSpace(ctx context.Context, id uuid.UUID, until time.Time) error
	// Reap returns jobs whose worker stopped heartbeating before staleBefore.
	Reap(ctx context.Context, staleBefore time.Time) (int, error)
}

// PGSource implements JobSource on the media table using
// SELECT ... FOR UPDATE SKIP LOCKED.
type PGSource struct {
	q           *dbq.Queries
	maxAttempts int
}

var _ JobSource = (*PGSource)(nil)

func NewPGSource(q *dbq.Queries, maxAttempts int) *PGSource {
	return &PGSource{q: q, maxAttempts: maxAttempts}
}

func (s *PGSource) Claim(ctx context.Context) (Job, bool, error) {
	m, err := s.q.ClaimNextJob(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	return Job{ID: m.ID, Attempts: int(m.Attempts)}, true, nil
}

func (s *PGSource) Heartbeat(ctx context.Context, id uuid.UUID) error {
	return s.q.HeartbeatJob(ctx, id)
}

// Complete is a no-op: the pipeline already moved the row to 'ready' (or
// deleted it) as part of its own writes.
func (s *PGSource) Complete(context.Context, uuid.UUID) error { return nil }

func (s *PGSource) Retry(ctx context.Context, id uuid.UUID, attempts int, at time.Time, errMsg string) error {
	return s.q.RescheduleJob(ctx, dbq.RescheduleJobParams{
		ID: id, Status: "pending", Attempts: int32(attempts), NextAttemptAt: at, LastError: &errMsg, //nolint:gosec // small
	})
}

func (s *PGSource) Fail(ctx context.Context, id uuid.UUID, attempts int, errMsg string) error {
	return s.q.RescheduleJob(ctx, dbq.RescheduleJobParams{
		ID: id, Status: "failed", Attempts: int32(attempts), NextAttemptAt: time.Now(), LastError: &errMsg, //nolint:gosec // small
	})
}

func (s *PGSource) Defer(ctx context.Context, id uuid.UUID, until time.Time) error {
	return s.q.DeferJob(ctx, dbq.DeferJobParams{ID: id, NextAttemptAt: until})
}

func (s *PGSource) DeferNoSpace(ctx context.Context, id uuid.UUID, until time.Time) error {
	return s.q.DeferJobNoSpace(ctx, dbq.DeferJobNoSpaceParams{ID: id, NextAttemptAt: until})
}

func (s *PGSource) Reap(ctx context.Context, staleBefore time.Time) (int, error) {
	ids, err := s.q.ReapStuckJobs(ctx, dbq.ReapStuckJobsParams{MaxAttempts: int32(s.maxAttempts), StaleBefore: &staleBefore}) //nolint:gosec // small
	return len(ids), err
}
