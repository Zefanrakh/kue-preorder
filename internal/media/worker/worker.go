// Package worker holds the media module's background jobs
// (docs/architecture.md §9.10, §21): the daily cleanup of unused photos, and
// the deletion from Storage of each one it marked (#96, ADR 0005).
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/media"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/jobs"
	"github.com/Zefanrakh/kue-preorder/internal/platform/outbox"
)

// CleanUploadsArgs asks for one sweep of the uploads.
type CleanUploadsArgs struct{}

// Kind implements river.JobArgs.
func (CleanUploadsArgs) Kind() string { return "clean-uploads" }

// PurgeUploadArgs asks for the object of an upload the cleanup deleted to be
// removed from Storage.
// It keeps River's default retries, about three weeks of backoff; past them,
// the daily sweep sends the event again for an upload still not purged.
type PurgeUploadArgs struct {
	TenantID uuid.UUID     `json:"tenant_id"`
	Purpose  media.Purpose `json:"purpose"`
	Path     string        `json:"path"`
}

// Kind implements river.JobArgs.
func (PurgeUploadArgs) Kind() string { return "purge-upload" }

// Deps are what the workers work with.
type Deps struct {
	Cleaner *media.Cleaner
	Tenants identity.TenantResolver
	Logger  *slog.Logger
}

// Register adds the media module's workers.
func Register(workers *river.Workers, d Deps) {
	river.AddWorker(workers, &cleanWorker{deps: d})
	river.AddWorker(workers, &purgeWorker{deps: d})
}

// Periodic lists the daily sweep: at 03.30 WIB, when nobody edits products,
// and at start, so a worker that was down catches up.
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(jobs.DailyAt(3, 30), func() (river.JobArgs, *river.InsertOpts) {
			return CleanUploadsArgs{}, &river.InsertOpts{MaxAttempts: 3}
		}, &river.PeriodicJobOpts{RunOnStart: true}),
	}
}

// Subscriptions maps outbox events to the jobs they start.
func Subscriptions() map[string][]jobs.Subscriber {
	return map[string][]jobs.Subscriber{"media.upload.deleted": {purgeUpload}}
}

func purgeUpload(e outbox.Stored) (river.JobArgs, error) {
	var args PurgeUploadArgs
	if err := json.Unmarshal(e.Payload, &args); err != nil {
		return nil, fmt.Errorf("read event %d: %w", e.Seq, err)
	}
	args.TenantID = e.TenantID
	return args, nil
}

type cleanWorker struct {
	river.WorkerDefaults[CleanUploadsArgs]
	deps Deps
}

func (w *cleanWorker) Work(ctx context.Context, _ *river.Job[CleanUploadsArgs]) error {
	swept, err := w.deps.Cleaner.Sweep(ctx, w.deps.Tenants.TenantID(ctx))
	if swept != (media.Swept{}) {
		w.deps.Logger.InfoContext(ctx, "uploads swept", slog.Int("unreferenced", swept.Unreferenced),
			slog.Int("referenced_again", swept.Referenced), slog.Int("deleted", swept.Deleted), slog.Int("purge_again", swept.Repurged))
	}
	return err
}

type purgeWorker struct {
	river.WorkerDefaults[PurgeUploadArgs]
	deps Deps
}

// Work removes the object. An upload not marked deleted is never touched,
// nor one that does not exist, and asking again cannot change that, so the
// job is cancelled.
func (w *purgeWorker) Work(ctx context.Context, job *river.Job[PurgeUploadArgs]) error {
	tenant := job.Args.TenantID
	if tenant == uuid.Nil {
		tenant = w.deps.Tenants.TenantID(ctx)
	}
	err := w.deps.Cleaner.Purge(ctx, tenant, job.Args.Purpose, job.Args.Path)
	if errors.Is(err, media.ErrNotDeleted) || errors.Is(err, apperr.ErrNotFound) {
		w.deps.Logger.ErrorContext(ctx, "upload not purged", slog.String("path", job.Args.Path), slog.Any("error", err))
		return river.JobCancel(err)
	}
	if err == nil {
		w.deps.Logger.InfoContext(ctx, "upload purged", slog.String("bucket", job.Args.Purpose.Bucket()), slog.String("path", job.Args.Path))
	}
	return err
}
