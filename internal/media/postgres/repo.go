package postgres

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/media"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db"
)

// Repository implements media.Repository. Every query runs through db.Conn,
// so it joins the caller's transaction (platform/db.Tx) when there is one.
type Repository struct {
	db *db.DB
}

var _ media.Repository = (*Repository)(nil)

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

// UploadExists implements media.Repository.
func (r *Repository) UploadExists(ctx context.Context, tenantID uuid.UUID, purpose media.Purpose, path string) (bool, error) {
	return r.q(ctx).UploadExists(ctx, UploadExistsParams{TenantID: tenantID, Purpose: string(purpose), Path: path})
}
