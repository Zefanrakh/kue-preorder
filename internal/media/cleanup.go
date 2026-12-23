package media

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
	"github.com/Zefanrakh/kue-preorder/internal/platform/outbox"
)

// UnusedFor is how long the daily cleanup must find an upload unreferenced
// before it deletes it (#96, ADR 0005). It is counted from the first
// cleanup that found nothing pointing at the upload, not from the upload:
// a product photo replaced today was uploaded long ago, and storefront
// pages cached before the change may still show it for a while. A week
// also leaves time for a product form left open overnight.
const UnusedFor = 7 * 24 * time.Hour

// InUse tells which of paths something still points at, in the caller's
// transaction: catalog for product photos (image_path), payments for proofs
// (proof_path).
type InUse func(ctx context.Context, tenantID uuid.UUID, paths []string) ([]string, error)

// LiveUpload is an upload not deleted, as the cleanup sees it.
type LiveUpload struct {
	Purpose   Purpose
	Path      string
	CreatedAt time.Time
	// UnreferencedSince is when a cleanup first found nothing pointing at it;
	// nil while something does.
	UnreferencedSince *time.Time
}

// CleanupRepository is what the cleanup reads and marks of the uploads. It
// works in the caller's transaction.
type CleanupRepository interface {
	LiveUploads(ctx context.Context, tenantID uuid.UUID) ([]LiveUpload, error)
	// MarkUnreferenced sets UnreferencedSince to at on those of paths that
	// have none; MarkReferenced clears it.
	MarkUnreferenced(ctx context.Context, tenantID uuid.UUID, purpose Purpose, paths []string, at time.Time) error
	MarkReferenced(ctx context.Context, tenantID uuid.UUID, purpose Purpose, paths []string) error
	// LockUnreferenced holds the upload until the transaction ends when it
	// is not deleted and unreferenced since cutoff or before; false otherwise.
	LockUnreferenced(ctx context.Context, tenantID uuid.UUID, purpose Purpose, path string, cutoff time.Time) (bool, error)
	MarkDeleted(ctx context.Context, tenantID uuid.UUID, purpose Purpose, path string, at time.Time) error
	// DeletedUpload tells whether the upload is marked deleted and whether
	// its object was purged; ErrNotFound when there is no such upload.
	DeletedUpload(ctx context.Context, tenantID uuid.UUID, purpose Purpose, path string) (deleted, purged bool, err error)
	// PendingPurges returns the uploads deleted before before whose objects
	// are not purged yet.
	PendingPurges(ctx context.Context, tenantID uuid.UUID, before time.Time) ([]Deleted, error)
	MarkPurged(ctx context.Context, tenantID uuid.UUID, purpose Purpose, path string, at time.Time) error
	Publish(ctx context.Context, e outbox.Event) error
}

// Deleted is an upload the cleanup deleted.
type Deleted struct {
	Purpose Purpose
	Path    string
}

// Transactor runs a unit of work in one transaction; *db.DB implements it.
type Transactor interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
}

// CleanerDeps are what Cleaner works with; all are required.
type CleanerDeps struct {
	Repo   CleanupRepository
	Store  Store
	Photos InUse
	Proofs InUse
	Tx     Transactor
	Clock  clock.Clock
	Logger *slog.Logger
}

// Cleaner deletes the uploads nothing points at any more (§9.10, #96): ones
// never used, and product photos after they were replaced. It acts for no
// person; the worker runs it.
type Cleaner struct {
	repo   CleanupRepository
	store  Store
	inUse  map[Purpose]InUse
	tx     Transactor
	clock  clock.Clock
	logger *slog.Logger
}

// NewCleaner returns a Cleaner over d.
func NewCleaner(d CleanerDeps) *Cleaner {
	return &Cleaner{
		repo: d.Repo, store: d.Store, tx: d.Tx, clock: d.Clock, logger: d.Logger,
		inUse: map[Purpose]InUse{PurposeProductPhoto: d.Photos, PurposePaymentProof: d.Proofs},
	}
}

// Swept is what one sweep did.
type Swept struct {
	// Unreferenced were found unreferenced for the first time; Referenced
	// were pointed at again and are kept.
	Unreferenced, Referenced int
	// Deleted were marked deleted, their objects to be purged.
	Deleted int
	// Repurged were deleted by an earlier sweep and still not purged: their
	// media.upload.deleted is sent again.
	Repurged int
}

// Sweep looks at every live upload of tenant once. Those nothing points at
// are marked from now; those pointed at again lose the mark. One marked for
// UnusedFor or longer is deleted: in its own transaction, holding its row,
// the references are asked again, so a path put to use meanwhile is kept,
// and a path being put to use right now (CheckProductPhoto holds the row)
// waits for that to commit first. The object goes from Storage after
// commit, through the outbox (media.upload.deleted, Purge). An upload an
// earlier sweep deleted whose object is still there gets its event again:
// its purge may have run out of retries, or reached a worker without
// Storage, which drops the event.
func (c *Cleaner) Sweep(ctx context.Context, tenant uuid.UUID) (Swept, error) {
	now := c.clock.Now()
	cutoff := now.Add(-UnusedFor)
	live, err := c.repo.LiveUploads(ctx, tenant)
	if err != nil {
		return Swept{}, err
	}
	var out Swept
	var due []LiveUpload
	err = c.tx.Tx(ctx, func(ctx context.Context) error {
		pending, err := c.repo.PendingPurges(ctx, tenant, now)
		if err != nil {
			return err
		}
		for _, d := range pending {
			if err := c.repo.Publish(ctx, deletedEvent(tenant, d, now)); err != nil {
				return err
			}
		}
		out.Repurged = len(pending)
		for _, purpose := range []Purpose{PurposeProductPhoto, PurposePaymentProof} {
			var ups []LiveUpload
			for _, u := range live {
				if u.Purpose == purpose {
					ups = append(ups, u)
				}
			}
			used, err := c.used(ctx, tenant, purpose, ups)
			if err != nil {
				return err
			}
			var unreferenced, referenced []string
			for _, u := range ups {
				switch {
				case used[u.Path] && u.UnreferencedSince != nil:
					referenced = append(referenced, u.Path)
				case used[u.Path]:
				case u.UnreferencedSince == nil:
					unreferenced = append(unreferenced, u.Path)
				case !u.UnreferencedSince.After(cutoff):
					due = append(due, u)
				}
			}
			if err := c.repo.MarkReferenced(ctx, tenant, purpose, referenced); err != nil {
				return err
			}
			if err := c.repo.MarkUnreferenced(ctx, tenant, purpose, unreferenced, now); err != nil {
				return err
			}
			out.Unreferenced += len(unreferenced)
			out.Referenced += len(referenced)
		}
		return nil
	})
	if err != nil {
		return out, fmt.Errorf("sweep uploads: %w", err)
	}
	var errs []error
	for _, u := range due {
		deleted, err := c.remove(ctx, tenant, u, now, cutoff)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if deleted {
			out.Deleted++
			c.logger.InfoContext(ctx, "upload deleted", slog.String("bucket", u.Purpose.Bucket()), slog.String("path", u.Path),
				slog.Time("unreferenced_since", *u.UnreferencedSince))
		}
	}
	return out, errors.Join(errs...)
}

// used asks who points at ups, in one call.
func (c *Cleaner) used(ctx context.Context, tenant uuid.UUID, purpose Purpose, ups []LiveUpload) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ups) == 0 {
		return out, nil
	}
	paths := make([]string, len(ups))
	for i, u := range ups {
		paths[i] = u.Path
	}
	got, err := c.inUse[purpose](ctx, tenant, paths)
	if err != nil {
		return nil, fmt.Errorf("references of %s: %w", purpose, err)
	}
	for _, p := range got {
		out[p] = true
	}
	return out, nil
}

// remove deletes u when it is still unreferenced since cutoff, holding its
// row while the references are asked once more.
func (c *Cleaner) remove(ctx context.Context, tenant uuid.UUID, u LiveUpload, now, cutoff time.Time) (bool, error) {
	var deleted bool
	err := c.tx.Tx(ctx, func(ctx context.Context) error {
		held, err := c.repo.LockUnreferenced(ctx, tenant, u.Purpose, u.Path, cutoff)
		if err != nil || !held {
			return err
		}
		used, err := c.used(ctx, tenant, u.Purpose, []LiveUpload{u})
		if err != nil {
			return err
		}
		if used[u.Path] {
			return c.repo.MarkReferenced(ctx, tenant, u.Purpose, []string{u.Path})
		}
		if err := c.repo.MarkDeleted(ctx, tenant, u.Purpose, u.Path, now); err != nil {
			return err
		}
		deleted = true
		return c.repo.Publish(ctx, deletedEvent(tenant, Deleted{Purpose: u.Purpose, Path: u.Path}, now))
	})
	if err != nil {
		return false, fmt.Errorf("delete upload %s/%s: %w", u.Purpose.Bucket(), u.Path, err)
	}
	return deleted, nil
}

// deletedEvent asks the worker to purge d's object from Storage.
func deletedEvent(tenant uuid.UUID, d Deleted, at time.Time) outbox.Event {
	return outbox.Event{
		TenantID: tenant, Aggregate: "upload", Type: "media.upload.deleted", At: at,
		Payload: map[string]any{"purpose": d.Purpose, "path": d.Path},
	}
}

// ErrNotDeleted refuses to purge an upload the cleanup has not marked
// deleted: its path may be in use.
var ErrNotDeleted = errors.New("media: upload is not marked deleted")

// Purge removes from Storage the object of an upload the cleanup marked
// deleted, and records when; purging again does nothing. It never touches
// an upload that is not marked deleted (ErrNotDeleted).
func (c *Cleaner) Purge(ctx context.Context, tenant uuid.UUID, purpose Purpose, path string) error {
	if !purpose.valid() {
		return fmt.Errorf("purge %s: unknown purpose %q", path, purpose)
	}
	deleted, purged, err := c.repo.DeletedUpload(ctx, tenant, purpose, path)
	if err != nil {
		return fmt.Errorf("purge %s/%s: %w", purpose.Bucket(), path, err)
	}
	if !deleted {
		return fmt.Errorf("purge %s/%s: %w", purpose.Bucket(), path, ErrNotDeleted)
	}
	if purged {
		return nil
	}
	if err := c.store.Delete(ctx, purpose.Bucket(), path); err != nil {
		return fmt.Errorf("purge %s/%s: %w", purpose.Bucket(), path, err)
	}
	return c.repo.MarkPurged(ctx, tenant, purpose, path, c.clock.Now())
}
