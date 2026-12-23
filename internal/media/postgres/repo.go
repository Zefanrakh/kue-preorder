package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Zefanrakh/kue-preorder/internal/media"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db"
	"github.com/Zefanrakh/kue-preorder/internal/platform/outbox"
)

// Repository implements media.Repository. Every query runs through db.Conn,
// so it joins the caller's transaction (platform/db.Tx) when there is one.
type Repository struct {
	db *db.DB
}

var (
	_ media.Repository        = (*Repository)(nil)
	_ media.CleanupRepository = (*Repository)(nil)
)

// NewRepository returns a repository over d.
func NewRepository(d *db.DB) *Repository {
	return &Repository{db: d}
}

func (r *Repository) q(ctx context.Context) *Queries {
	return New(r.db.Conn(ctx))
}

// AddUpload implements media.Repository.
func (r *Repository) AddUpload(ctx context.Context, tenantID uuid.UUID, u media.Upload) error {
	if u.SizeBytes < 0 || u.SizeBytes > media.MaxImageBytes {
		return fmt.Errorf("upload of %d bytes", u.SizeBytes)
	}
	size := int32(u.SizeBytes) //nolint:gosec // within 0..MaxImageBytes, checked above
	return r.q(ctx).AddUpload(ctx, AddUploadParams{
		TenantID: tenantID, Purpose: string(u.Purpose), Path: u.Path, ContentType: u.ContentType,
		SizeBytes: size, UploadedBy: u.UploadedBy, CreatedAt: u.CreatedAt,
	})
}

// LockUpload implements media.Repository.
func (r *Repository) LockUpload(ctx context.Context, tenantID uuid.UUID, purpose media.Purpose, path string) (bool, error) {
	_, err := r.q(ctx).UseLiveUpload(ctx, UseLiveUploadParams{TenantID: tenantID, Purpose: string(purpose), Path: path})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// LiveUploads implements media.CleanupRepository.
func (r *Repository) LiveUploads(ctx context.Context, tenantID uuid.UUID) ([]media.LiveUpload, error) {
	rows, err := r.q(ctx).LiveUploads(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]media.LiveUpload, len(rows))
	for i, row := range rows {
		out[i] = media.LiveUpload{Purpose: media.Purpose(row.Purpose), Path: row.Path, CreatedAt: row.CreatedAt, UnreferencedSince: row.UnreferencedSince}
	}
	return out, nil
}

// MarkUnreferenced implements media.CleanupRepository.
func (r *Repository) MarkUnreferenced(ctx context.Context, tenantID uuid.UUID, purpose media.Purpose, paths []string, at time.Time) error {
	if len(paths) == 0 {
		return nil
	}
	_, err := r.q(ctx).MarkUnreferenced(ctx, MarkUnreferencedParams{Now: &at, TenantID: tenantID, Purpose: string(purpose), Paths: paths})
	return err
}

// MarkReferenced implements media.CleanupRepository.
func (r *Repository) MarkReferenced(ctx context.Context, tenantID uuid.UUID, purpose media.Purpose, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	_, err := r.q(ctx).MarkReferenced(ctx, MarkReferencedParams{TenantID: tenantID, Purpose: string(purpose), Paths: paths})
	return err
}

// LockUnreferenced implements media.CleanupRepository.
func (r *Repository) LockUnreferenced(ctx context.Context, tenantID uuid.UUID, purpose media.Purpose, path string, cutoff time.Time) (bool, error) {
	_, err := r.q(ctx).LockUnreferenced(ctx, LockUnreferencedParams{TenantID: tenantID, Purpose: string(purpose), Path: path, Cutoff: &cutoff})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// MarkDeleted implements media.CleanupRepository.
func (r *Repository) MarkDeleted(ctx context.Context, tenantID uuid.UUID, purpose media.Purpose, path string, at time.Time) error {
	n, err := r.q(ctx).MarkDeleted(ctx, MarkDeletedParams{Now: &at, TenantID: tenantID, Purpose: string(purpose), Path: path})
	if err == nil && n != 1 {
		err = fmt.Errorf("mark %s deleted: %d rows", path, n)
	}
	return err
}

// PendingPurges implements media.CleanupRepository.
func (r *Repository) PendingPurges(ctx context.Context, tenantID uuid.UUID, before time.Time) ([]media.Deleted, error) {
	rows, err := r.q(ctx).PendingPurges(ctx, PendingPurgesParams{TenantID: tenantID, Before: &before})
	if err != nil {
		return nil, err
	}
	out := make([]media.Deleted, len(rows))
	for i, row := range rows {
		out[i] = media.Deleted{Purpose: media.Purpose(row.Purpose), Path: row.Path}
	}
	return out, nil
}

// DeletedUpload implements media.CleanupRepository.
func (r *Repository) DeletedUpload(ctx context.Context, tenantID uuid.UUID, purpose media.Purpose, path string) (bool, bool, error) {
	row, err := r.q(ctx).DeletedUpload(ctx, DeletedUploadParams{TenantID: tenantID, Purpose: string(purpose), Path: path})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, apperr.ErrNotFound
	}
	if err != nil {
		return false, false, err
	}
	return row.DeletedAt != nil, row.PurgedAt != nil, nil
}

// MarkPurged implements media.CleanupRepository.
func (r *Repository) MarkPurged(ctx context.Context, tenantID uuid.UUID, purpose media.Purpose, path string, at time.Time) error {
	return r.q(ctx).MarkPurged(ctx, MarkPurgedParams{Now: &at, TenantID: tenantID, Purpose: string(purpose), Path: path})
}

// Publish implements media.CleanupRepository.
func (r *Repository) Publish(ctx context.Context, e outbox.Event) error {
	return outbox.Append(ctx, r.db.Conn(ctx), e)
}
