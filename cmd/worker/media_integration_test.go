//go:build integration

package main

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

// bucket stands in for Supabase Storage and records what was deleted.
type bucket struct {
	mu      sync.Mutex
	deleted []string
}

func (b *bucket) Put(context.Context, string, string, string, string, []byte) error { return nil }

func (b *bucket) SignedURL(context.Context, string, string, time.Duration) (string, error) {
	return "", nil
}

func (b *bucket) Delete(_ context.Context, bucket, path string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.deleted = append(b.deleted, bucket+"/"+path)
	return nil
}

func (b *bucket) gone() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.deleted)
}

// The worker sweeps the uploads when it starts: the photo nothing has shown
// for eight days is deleted, its object removed from Storage through the
// outbox, and recorded; the photo a product shows is kept and unmarked.
func TestWorker_DeletesUnusedPhotos(t *testing.T) {
	d := dbtest.New(t)
	ctx := t.Context()
	tenant, at := dbtest.DefaultTenantID, wib(5, 10, 0)
	unused, shown := tenant.String()+"/"+uuid.NewString()+".jpg", tenant.String()+"/"+uuid.NewString()+".jpg"
	for _, p := range []string{unused, shown} {
		_, err := d.Pool().Exec(ctx, `insert into uploads (tenant_id, purpose, path, content_type, size_bytes, uploaded_by, created_at, unreferenced_since)
			values ($1, 'product_photo', $2, 'image/jpeg', 100, $3, $4, $4)`, tenant, p, uuid.New(), at.Add(-8*24*time.Hour))
		noErr(t, err)
	}
	_, err := d.Pool().Exec(ctx, "insert into products (tenant_id, name, slug, image_path) values ($1, 'Bolu', 'bolu', $2)", tenant, shown)
	noErr(t, err)
	store := &bucket{}
	publisher := startWith(t, d, at, store)

	eventually(t, "the unused photo purged", func() bool {
		_, _ = publisher.PublishBatch(ctx)
		var purged bool
		noErr(t, d.Pool().QueryRow(ctx, "select purged_at is not null from uploads where path = $1", unused).Scan(&purged))
		return purged
	})

	if got := store.gone(); !slices.Equal(got, []string{"products/" + unused}) {
		t.Errorf("Storage deleted %v, want the unused photo only", got)
	}
	var since *time.Time
	var deleted bool
	noErr(t, d.Pool().QueryRow(ctx, "select unreferenced_since, deleted_at is not null from uploads where path = $1", shown).Scan(&since, &deleted))
	if since != nil || deleted {
		t.Errorf("shown photo: unreferenced since %v, deleted %t; want kept and unmarked", since, deleted)
	}
}

// Without Storage (no SUPABASE_SECRET_KEY) the worker runs no cleanup: the
// jobs that run at start are there, the sweep is not.
func TestWorker_NoCleanupWithoutStorage(t *testing.T) {
	d := dbtest.New(t)
	ctx := t.Context()
	start(t, d, wib(5, 10, 0))

	eventually(t, "the jobs that run at start", func() bool {
		var n int
		noErr(t, d.Pool().QueryRow(ctx, "select count(*) from river.river_job where kind = 'expire-lots'").Scan(&n))
		return n > 0
	})

	var n int
	noErr(t, d.Pool().QueryRow(ctx, "select count(*) from river.river_job where kind in ('clean-uploads', 'purge-upload')").Scan(&n))
	if n != 0 {
		t.Errorf("%d cleanup jobs without Storage, want none", n)
	}
}
