//go:build integration

package postgres_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

// The database refuses what the service never writes: the last line of
// defence for the rules of §9.10.
func TestUploadsSchema_Constraints(t *testing.T) {
	d := dbtest.New(t)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	other := dbtest.CreateTenant(t, d, "Toko Lain")
	id := uuid.NewString()
	insert := func(tenant uuid.UUID, purpose, path, contentType string, size int) error {
		_, err := d.Pool().Exec(ctx, `insert into uploads (tenant_id, purpose, path, content_type, size_bytes, uploaded_by, created_at)
			values ($1, $2, $3, $4, $5, $6, $7)`, tenant, purpose, path, contentType, size, uuid.New(), time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC))
		return err
	}
	path := tenant.String() + "/" + id + ".jpg"
	if err := insert(tenant, "product_photo", path, "image/jpeg", 100); err != nil {
		t.Fatalf("a valid upload: %v", err)
	}
	if err := insert(tenant, "payment_proof", tenant.String()+"/"+uuid.NewString()+".webp", "image/webp", 5<<20); err != nil {
		t.Fatalf("a valid proof of 5 MiB: %v", err)
	}

	tests := map[string]struct {
		tenant              uuid.UUID
		purpose, path, kind string
		size                int
		code                string
	}{
		"unknown purpose":         {tenant, "avatar", tenant.String() + "/" + uuid.NewString() + ".jpg", "image/jpeg", 100, "23514"},
		"SVG":                     {tenant, "product_photo", tenant.String() + "/" + uuid.NewString() + ".svg", "image/svg+xml", 100, "23514"},
		"empty":                   {tenant, "product_photo", tenant.String() + "/" + uuid.NewString() + ".jpg", "image/jpeg", 0, "23514"},
		"over 5 MiB":              {tenant, "product_photo", tenant.String() + "/" + uuid.NewString() + ".jpg", "image/jpeg", 5<<20 + 1, "23514"},
		"under another tenant":    {other, "product_photo", tenant.String() + "/" + uuid.NewString() + ".jpg", "image/jpeg", 100, "23514"},
		"no tenant folder":        {tenant, "product_photo", uuid.NewString() + ".jpg", "image/jpeg", 100, "23514"},
		"climbing out":            {tenant, "product_photo", tenant.String() + "/../" + uuid.NewString() + ".jpg", "image/jpeg", 100, "23514"},
		"extension of other type": {tenant, "product_photo", tenant.String() + "/" + uuid.NewString() + ".png", "image/jpeg", 100, "23514"},
		"uppercase extension":     {tenant, "product_photo", tenant.String() + "/" + uuid.NewString() + ".JPG", "image/jpeg", 100, "23514"},
		"the same upload twice":   {tenant, "product_photo", path, "image/jpeg", 100, "23505"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := insert(tt.tenant, tt.purpose, tt.path, tt.kind, tt.size)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != tt.code {
				t.Errorf("error = %v, want SQLSTATE %s", err, tt.code)
			}
		})
	}
}
