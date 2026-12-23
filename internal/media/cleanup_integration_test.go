//go:build integration

package media_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/media"
	"github.com/Zefanrakh/kue-preorder/internal/media/postgres"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db"
)

// cleanup is a Cleaner whose references are the products table, read in the
// caller's transaction as catalog reads it (another module: plain SQL here),
// and the proofs in proofs.
type cleanup struct {
	*env
	clock   *clock.Fake
	cleaner *media.Cleaner
	proofs  []string
}

func newCleanup(t *testing.T) *cleanup {
	t.Helper()
	c := &cleanup{env: newEnv(t), clock: clock.NewFake(now)}
	photos := func(ctx context.Context, tenant uuid.UUID, paths []string) ([]string, error) {
		rows, err := c.d.Conn(ctx).Query(ctx, "select distinct image_path from products where tenant_id = $1 and image_path = any($2)", tenant, paths)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return nil, err
			}
			out = append(out, p)
		}
		return out, rows.Err()
	}
	proofs := func(_ context.Context, _ uuid.UUID, paths []string) ([]string, error) {
		var out []string
		for _, p := range paths {
			if slices.Contains(c.proofs, p) {
				out = append(out, p)
			}
		}
		return out, nil
	}
	c.cleaner = media.NewCleaner(media.CleanerDeps{
		Repo: postgres.NewRepository(c.d), Store: c.store, Photos: photos, Proofs: proofs,
		Tx: c.d, Clock: c.clock, Logger: slog.New(slog.DiscardHandler),
	})
	return c
}

// upload is a photo of purpose uploaded now.
func (c *cleanup) upload(t *testing.T, purpose media.Purpose) string {
	t.Helper()
	u, err := media.NewService(media.Deps{
		Repo: postgres.NewRepository(c.d), Store: c.store, Clock: c.clock,
		Principals: principals{p: identity.Principal{AuthUserID: uuid.New(), TenantID: c.tenant, Roles: []identity.Role{identity.RoleOwner}}},
	}).Upload(t.Context(), purpose, image(jpegHead, 100))
	if err != nil {
		t.Fatal(err)
	}
	return u.Path
}

// show makes a product show path, or no photo when path is empty.
func (c *cleanup) show(t *testing.T, slug, path string) {
	t.Helper()
	var image *string
	if path != "" {
		image = &path
	}
	if _, err := c.d.Pool().Exec(t.Context(), `insert into products (tenant_id, name, slug, image_path) values ($1, $2, $2, $3)
		on conflict (tenant_id, slug) do update set image_path = excluded.image_path`, c.tenant, slug, image); err != nil {
		t.Fatal(err)
	}
}

func (c *cleanup) sweep(t *testing.T) media.Swept {
	t.Helper()
	swept, err := c.cleaner.Sweep(t.Context(), c.tenant)
	if err != nil {
		t.Fatalf("Sweep() error = %v", err)
	}
	return swept
}

// state is an upload's marks: "live", "unreferenced", "deleted", "purged".
func (c *cleanup) state(t *testing.T, path string) string {
	t.Helper()
	var since, deleted, purged *time.Time
	if err := c.d.Pool().QueryRow(t.Context(), "select unreferenced_since, deleted_at, purged_at from uploads where path = $1", path).Scan(&since, &deleted, &purged); err != nil {
		t.Fatal(err)
	}
	switch {
	case purged != nil:
		return "purged"
	case deleted != nil:
		return "deleted"
	case since != nil:
		return "unreferenced"
	}
	return "live"
}

// deletedEvents are the paths of the media.upload.deleted events written.
func (c *cleanup) deletedEvents(t *testing.T) []string {
	t.Helper()
	rows, err := c.d.Pool().Query(t.Context(), "select payload ->> 'path' from outbox where event_type = 'media.upload.deleted' order by created_at")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// An upload nobody uses is deleted a week after the first sweep found it so,
// not before; a product's photo is kept, and goes a week after it was
// replaced, though it was uploaded long before; a proof a payment keeps is
// kept for good; an upload put to use again loses its mark.
func TestCleaner_DeletesAfterAWeekUnreferenced(t *testing.T) {
	c := newCleanup(t)
	unused, shown, proof, back := c.upload(t, media.PurposeProductPhoto), c.upload(t, media.PurposeProductPhoto), c.upload(t, media.PurposePaymentProof), c.upload(t, media.PurposeProductPhoto)
	c.show(t, "bolu", shown)
	c.proofs = []string{proof}

	if s := c.sweep(t); s != (media.Swept{Unreferenced: 2}) {
		t.Fatalf("first sweep = %+v, want the unused photo and the one not shown yet marked", s)
	}
	c.clock.Advance(3 * 24 * time.Hour)
	c.show(t, "donut", back)
	if s := c.sweep(t); s != (media.Swept{Referenced: 1}) {
		t.Fatalf("day 3 = %+v, want the photo put to use unmarked", s)
	}
	c.clock.Advance(4*24*time.Hour - time.Minute)
	if s := c.sweep(t); s.Deleted != 0 || c.state(t, unused) != "unreferenced" {
		t.Fatalf("a minute short of a week = %+v, %s; want nothing deleted", s, c.state(t, unused))
	}
	c.clock.Advance(time.Minute)

	s := c.sweep(t)

	if s.Deleted != 1 || c.state(t, unused) != "deleted" || !slices.Equal(c.deletedEvents(t), []string{unused}) {
		t.Fatalf("a week on = %+v, %s, events %v; want the unused photo deleted, its object to purge", s, c.state(t, unused), c.deletedEvents(t))
	}
	for _, p := range []string{shown, proof, back} {
		if got := c.state(t, p); got != "live" {
			t.Errorf("%s = %s, want live", p, got)
		}
	}
	if err := c.owner().CheckProductPhoto(t.Context(), c.tenant, unused); !errors.Is(err, apperr.ErrNotFound) {
		t.Errorf("CheckProductPhoto(deleted) = %v, want ErrNotFound", err)
	}
	if len(c.store.deleted) != 0 {
		t.Errorf("Storage deleted %v during the sweep; it goes through the outbox", c.store.deleted)
	}

	c.show(t, "bolu", c.upload(t, media.PurposeProductPhoto)) // a new photo replaces the old one
	c.sweep(t)
	c.clock.Advance(7*24*time.Hour - time.Minute)
	if c.sweep(t); c.state(t, shown) != "unreferenced" {
		t.Fatalf("replaced photo after 6 days 23:59 = %s, want kept", c.state(t, shown))
	}
	c.clock.Advance(time.Minute)
	if c.sweep(t); c.state(t, shown) != "deleted" || c.state(t, proof) != "live" {
		t.Errorf("a week after it was replaced: photo %s, proof %s; want the photo deleted, the proof kept", c.state(t, shown), c.state(t, proof))
	}
}

// Purge removes the object of a deleted upload once and records it; it
// never touches an upload still live, and a Storage failure leaves it to
// try again.
func TestCleaner_Purge(t *testing.T) {
	c := newCleanup(t)
	gone, live := c.upload(t, media.PurposePaymentProof), c.upload(t, media.PurposePaymentProof)
	c.proofs = []string{live}
	c.sweep(t)
	c.clock.Advance(media.UnusedFor)
	c.sweep(t)

	c.store.err = errors.New("storage: HTTP 503")
	if err := c.cleaner.Purge(t.Context(), c.tenant, media.PurposePaymentProof, gone); err == nil || c.state(t, gone) != "deleted" {
		t.Fatalf("Purge() with Storage down = %v, %s; want an error and the upload still to purge", err, c.state(t, gone))
	}
	c.store.err = nil
	c.clock.Advance(24 * time.Hour)
	if s := c.sweep(t); s.Repurged != 1 || !slices.Equal(c.deletedEvents(t), []string{gone, gone}) {
		t.Fatalf("next sweep = %+v, events %v; want the purge asked for again", s, c.deletedEvents(t))
	}

	if err := c.cleaner.Purge(t.Context(), c.tenant, media.PurposePaymentProof, gone); err != nil {
		t.Fatal(err)
	}

	if c.state(t, gone) != "purged" || !slices.Equal(c.store.deleted, []string{"payment-proofs/" + gone}) {
		t.Errorf("after Purge: %s, Storage deleted %v; want purged, the object deleted from payment-proofs", c.state(t, gone), c.store.deleted)
	}
	if err := c.cleaner.Purge(t.Context(), c.tenant, media.PurposePaymentProof, gone); err != nil || len(c.store.deleted) != 1 {
		t.Errorf("Purge() again = %v with %d deletes; want nothing more", err, len(c.store.deleted))
	}
	c.clock.Advance(24 * time.Hour)
	if s := c.sweep(t); s.Repurged != 0 {
		t.Errorf("sweep after the purge = %+v, want nothing asked again", s)
	}
	if err := c.cleaner.Purge(t.Context(), c.tenant, media.PurposePaymentProof, live); !errors.Is(err, media.ErrNotDeleted) || len(c.store.deleted) != 1 {
		t.Errorf("Purge(live) = %v; want ErrNotDeleted and nothing deleted", err)
	}
	if err := c.cleaner.Purge(t.Context(), c.tenant, media.PurposeProductPhoto, gone); !errors.Is(err, apperr.ErrNotFound) {
		t.Errorf("Purge(wrong purpose) = %v, want ErrNotFound", err)
	}
}

// Putting a marked photo to use clears its mark: let go again, it gets a
// whole new week, even when no sweep saw it in use.
func TestCleaner_UseClearsTheMark(t *testing.T) {
	c := newCleanup(t)
	path := c.upload(t, media.PurposeProductPhoto)
	c.sweep(t)
	c.clock.Advance(6 * 24 * time.Hour)

	if err := c.owner().CheckProductPhoto(t.Context(), c.tenant, path); err != nil {
		t.Fatal(err)
	}

	if got := c.state(t, path); got != "live" {
		t.Fatalf("after use = %s, want unmarked", got)
	}
	c.sweep(t) // the product let it go again before this sweep
	c.clock.Advance(24 * time.Hour)
	if c.sweep(t); c.state(t, path) != "unreferenced" {
		t.Errorf("a day after it was let go = %s, want kept", c.state(t, path))
	}
}

// The sweep asks the references again while it holds the row: a product
// that came to show the photo after the sweep's first look, written by a
// path that skipped media's check, still keeps it.
func TestCleaner_ReChecksUnderTheLock(t *testing.T) {
	c := newCleanup(t)
	path := c.upload(t, media.PurposeProductPhoto)
	c.sweep(t)
	c.clock.Advance(media.UnusedFor)
	looks := 0
	late := func(_ context.Context, _ uuid.UUID, paths []string) ([]string, error) {
		looks++
		if looks == 1 {
			return nil, nil
		}
		return paths, nil
	}
	none := func(context.Context, uuid.UUID, []string) ([]string, error) { return nil, nil }
	c.cleaner = media.NewCleaner(media.CleanerDeps{
		Repo: postgres.NewRepository(c.d), Store: c.store, Photos: late, Proofs: none,
		Tx: c.d, Clock: c.clock, Logger: slog.New(slog.DiscardHandler),
	})

	s := c.sweep(t)

	if s.Deleted != 0 || looks != 2 || c.state(t, path) != "live" || len(c.deletedEvents(t)) != 0 {
		t.Errorf("Sweep() = %+v after %d looks, %s; want the photo kept and unmarked", s, looks, c.state(t, path))
	}
}

// A photo being put to use while the sweep deletes it is kept: the product
// form's transaction holds the upload (CheckProductPhoto), so the sweep
// waits for it to commit, then finds the product pointing at it.
func TestCleaner_NeverDeletesAPathPutToUse(t *testing.T) {
	c := newCleanup(t)
	path := c.upload(t, media.PurposeProductPhoto)
	c.sweep(t)
	c.clock.Advance(media.UnusedFor)
	checked, release, saved := make(chan error, 1), make(chan struct{}), make(chan error, 1)
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo) // a failing test must not leave the transaction open
	go func() {
		saved <- c.d.Tx(context.WithoutCancel(t.Context()), func(ctx context.Context) error {
			err := c.owner().CheckProductPhoto(ctx, c.tenant, path)
			checked <- err
			if err != nil {
				return err
			}
			<-release
			_, err = c.d.Conn(ctx).Exec(ctx, "insert into products (tenant_id, name, slug, image_path) values ($1, 'Bolu', 'bolu', $2)", c.tenant, path)
			return err
		})
	}()
	if err := <-checked; err != nil {
		t.Fatalf("CheckProductPhoto() = %v", err)
	}
	swept := make(chan media.Swept, 1)
	go func() {
		s, _ := c.cleaner.Sweep(context.WithoutCancel(t.Context()), c.tenant)
		swept <- s
	}()
	waitForALock(t, c.d)
	select {
	case s := <-swept:
		t.Fatalf("Sweep() = %+v while the photo was being put to use, want it waiting", s)
	default:
	}

	letGo()

	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	if s := <-swept; s.Deleted != 0 || c.state(t, path) != "live" || len(c.deletedEvents(t)) != 0 {
		t.Errorf("Sweep() = %+v, %s; want the photo in use kept and unmarked", s, c.state(t, path))
	}
}

// waitForALock waits until some transaction waits for a row lock.
func waitForALock(t *testing.T, d *db.DB) {
	t.Helper()
	for range 500 { // 10 seconds
		var waiting int
		if err := d.Pool().QueryRow(t.Context(), "select count(distinct pid) from pg_locks where not granted").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("nobody waited for a lock")
}
