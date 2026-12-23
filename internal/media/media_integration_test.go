//go:build integration

package media_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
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
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

var now = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

type principals struct {
	p   identity.Principal
	err error
}

func (s principals) Principal(context.Context) (identity.Principal, error) { return s.p, s.err }

// put is one object a fakeStore was given.
type put struct {
	bucket, path, contentType, cacheControl string
	size                                    int
}

// fakeStore stands in for Supabase Storage; platform/storage tests the real
// client.
type fakeStore struct {
	mu      sync.Mutex
	puts    []put
	signed  []string // bucket/path
	deleted []string // bucket/path
	ttl     time.Duration
	err     error
}

func (f *fakeStore) Delete(_ context.Context, bucket, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.deleted = append(f.deleted, bucket+"/"+path)
	return nil
}

func (f *fakeStore) Put(_ context.Context, bucket, path, contentType, cacheControl string, body []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.puts = append(f.puts, put{bucket, path, contentType, cacheControl, len(body)})
	return nil
}

func (f *fakeStore) SignedURL(_ context.Context, bucket, path string, ttl time.Duration) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	f.signed, f.ttl = append(f.signed, bucket+"/"+path), ttl
	return "https://abc.supabase.co/storage/v1/object/sign/" + bucket + "/" + path + "?token=t", nil
}

// env is a database, a store, and services acting as callers of a tenant.
type env struct {
	d      *db.DB
	store  *fakeStore
	tenant uuid.UUID
}

func newEnv(t *testing.T) *env {
	t.Helper()
	return &env{d: dbtest.New(t), store: &fakeStore{}, tenant: dbtest.DefaultTenantID}
}

func (e *env) as(user uuid.UUID, tenant uuid.UUID, roles ...identity.Role) *media.Service {
	return media.NewService(media.Deps{
		Repo: postgres.NewRepository(e.d), Store: e.store, Clock: clock.NewFake(now),
		Principals: principals{p: identity.Principal{AuthUserID: user, TenantID: tenant, Roles: roles}},
	})
}

func (e *env) owner() *media.Service { return e.as(uuid.New(), e.tenant, identity.RoleOwner) }

// The first bytes of each format, as http.DetectContentType reads them.
var (
	jpegHead = []byte("\xff\xd8\xff\xe0\x00\x10JFIF")
	pngHead  = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	webpHead = []byte("RIFF\x24\x00\x00\x00WEBPVP8 ")
)

func image(head []byte, size int) []byte {
	return append(bytes.Clone(head), make([]byte, size-len(head))...)
}

func uploads(t *testing.T, d *db.DB) int {
	t.Helper()
	var n int
	if err := d.Pool().QueryRow(t.Context(), "select count(*) from uploads").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestUpload_StoresAndRecords(t *testing.T) {
	e := newEnv(t)
	ownerID := uuid.New()
	svc := e.as(ownerID, e.tenant, identity.RoleOwner)
	ctx := t.Context()

	// Product photos may be cached for a year; proofs, which can show bank
	// details on a shared device, never.
	tests := []struct {
		purpose  media.Purpose
		head     []byte
		bucket   string
		wantType string
		ext      string
		cache    string
	}{
		{media.PurposeProductPhoto, jpegHead, "products", "image/jpeg", ".jpg", "max-age=31536000"},
		{media.PurposeProductPhoto, webpHead, "products", "image/webp", ".webp", "max-age=31536000"},
		{media.PurposePaymentProof, pngHead, "payment-proofs", "image/png", ".png", "no-store"},
	}
	for i, tt := range tests {
		u, err := svc.Upload(ctx, tt.purpose, image(tt.head, 2000))
		if err != nil {
			t.Fatalf("Upload(%s %s) error = %v", tt.purpose, tt.wantType, err)
		}
		if !strings.HasPrefix(u.Path, e.tenant.String()+"/") || !strings.HasSuffix(u.Path, tt.ext) || u.ContentType != tt.wantType ||
			u.SizeBytes != 2000 || u.UploadedBy != ownerID || !u.CreatedAt.Equal(now) || u.Purpose != tt.purpose {
			t.Errorf("Upload(%s %s) = %+v", tt.purpose, tt.wantType, u)
		}
		if got := e.store.puts[i]; got != (put{tt.bucket, u.Path, tt.wantType, tt.cache, 2000}) {
			t.Errorf("stored %+v, want it in %s with its type and %q", got, tt.bucket, tt.cache)
		}
		var by uuid.UUID
		var size int
		if err := e.d.Pool().QueryRow(ctx, `select uploaded_by, size_bytes from uploads where tenant_id = $1 and purpose = $2 and path = $3 and content_type = $4 and created_at = $5`,
			e.tenant, string(tt.purpose), u.Path, tt.wantType, now).Scan(&by, &size); err != nil || by != ownerID || size != 2000 {
			t.Errorf("recorded upload: by %v, %d bytes, %v; want the owner, 2000", by, size, err)
		}
	}

	// The same bytes again are a new photo at a new path.
	a, err := svc.Upload(ctx, media.PurposeProductPhoto, image(jpegHead, 100))
	if err != nil {
		t.Fatal(err)
	}
	b, err := svc.Upload(ctx, media.PurposeProductPhoto, image(jpegHead, 100))
	if err != nil || a.Path == b.Path {
		t.Errorf("two uploads of the same bytes: %q and %q (%v), want two paths", a.Path, b.Path, err)
	}
}

func TestUpload_Refusals(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	photo := image(jpegHead, 100)

	tests := map[string]struct {
		svc     *media.Service
		purpose media.Purpose
		content []byte
		want    error
		field   string
	}{
		"kitchen":           {e.as(uuid.New(), e.tenant, identity.RoleKitchen), media.PurposeProductPhoto, photo, media.ErrForbidden, ""},
		"customer":          {e.as(uuid.New(), e.tenant), media.PurposePaymentProof, photo, media.ErrForbidden, ""},
		"no purpose":        {e.owner(), "", photo, nil, "purpose"},
		"unknown purpose":   {e.owner(), "avatar", photo, nil, "purpose"},
		"empty":             {e.owner(), media.PurposeProductPhoto, nil, nil, "content"},
		"one byte too many": {e.owner(), media.PurposeProductPhoto, image(jpegHead, media.MaxImageBytes+1), nil, "content"},
		"GIF":               {e.owner(), media.PurposeProductPhoto, []byte("GIF89a\x01\x00\x01\x00\x00\x00"), nil, "content"},
		"SVG":               {e.owner(), media.PurposeProductPhoto, []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), nil, "content"},
		"HTML":              {e.owner(), media.PurposeProductPhoto, []byte("<html><body>hi</body></html>"), nil, "content"},
		"PDF":               {e.owner(), media.PurposePaymentProof, []byte("%PDF-1.7\n"), nil, "content"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := tt.svc.Upload(ctx, tt.purpose, tt.content)
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
			var v *apperr.ValidationError
			if tt.field != "" && (!errors.As(err, &v) || v.Fields[tt.field] == "") {
				t.Errorf("error = %v, want a field error on %s", err, tt.field)
			}
		})
	}
	anonymous := media.NewService(media.Deps{
		Repo: postgres.NewRepository(e.d), Store: e.store, Clock: clock.NewFake(now), Principals: principals{err: identity.ErrUnauthenticated},
	})
	if _, err := anonymous.Upload(ctx, media.PurposeProductPhoto, photo); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Errorf("anonymous: error = %v, want ErrUnauthenticated", err)
	}
	if len(e.store.puts) != 0 || uploads(t, e.d) != 0 {
		t.Errorf("refused uploads stored %d objects and %d records, want none", len(e.store.puts), uploads(t, e.d))
	}
	if _, err := e.owner().Upload(ctx, media.PurposeProductPhoto, image(jpegHead, media.MaxImageBytes)); err != nil {
		t.Errorf("exactly MaxImageBytes: error = %v, want it stored", err)
	}
}

// Without Storage, or with Storage failing, the owner is told to try again
// and nothing is recorded: a recorded path always has a photo behind it.
func TestUpload_StorageUnavailable(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	photo := image(jpegHead, 100)

	unset := media.NewService(media.Deps{
		Repo: postgres.NewRepository(e.d), Clock: clock.NewFake(now),
		Principals: principals{p: identity.Principal{AuthUserID: uuid.New(), TenantID: e.tenant, Roles: []identity.Role{identity.RoleOwner}}},
	})
	if _, err := unset.Upload(ctx, media.PurposeProductPhoto, photo); !errors.Is(err, media.ErrNotConfigured) || !errors.Is(err, apperr.ErrUnavailable) {
		t.Errorf("no Storage: error = %v, want ErrNotConfigured (unavailable)", err)
	}
	// Input is still checked first, so the form shows its mistakes.
	if _, err := unset.Upload(ctx, media.PurposeProductPhoto, []byte("GIF89a")); errors.Is(err, apperr.ErrUnavailable) {
		t.Errorf("no Storage, a GIF: error = %v, want the field error first", err)
	}

	e.store.err = errors.New("storage: HTTP 503")
	if _, err := e.owner().Upload(ctx, media.PurposeProductPhoto, photo); !errors.Is(err, apperr.ErrUnavailable) || !strings.Contains(err.Error(), "HTTP 503") {
		t.Errorf("Storage failing: error = %v, want unavailable with the cause", err)
	}
	if n := uploads(t, e.d); n != 0 {
		t.Errorf("%d uploads recorded, want none", n)
	}
}

// A path is vouched for only in its tenant and for its purpose.
func TestCheck(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	other := dbtest.CreateTenant(t, e.d, "Toko Lain")
	product, err := e.owner().Upload(ctx, media.PurposeProductPhoto, image(jpegHead, 100))
	if err != nil {
		t.Fatal(err)
	}
	proof, err := e.owner().Upload(ctx, media.PurposePaymentProof, image(pngHead, 100))
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := e.as(uuid.New(), other, identity.RoleOwner).Upload(ctx, media.PurposeProductPhoto, image(jpegHead, 100))
	if err != nil {
		t.Fatal(err)
	}
	svc := e.owner()

	if err := svc.CheckProductPhoto(ctx, e.tenant, product.Path); err != nil {
		t.Errorf("CheckProductPhoto(own photo) = %v, want nil", err)
	}
	if err := svc.CheckPaymentProof(ctx, e.tenant, proof.Path); err != nil {
		t.Errorf("CheckPaymentProof(own proof) = %v, want nil", err)
	}
	for name, check := range map[string]error{
		"a proof as a product photo":   svc.CheckProductPhoto(ctx, e.tenant, proof.Path),
		"a product photo as a proof":   svc.CheckPaymentProof(ctx, e.tenant, product.Path),
		"another shop's photo":         svc.CheckProductPhoto(ctx, e.tenant, theirs.Path),
		"a photo asked for elsewhere":  svc.CheckProductPhoto(ctx, other, product.Path),
		"a path that was not uploaded": svc.CheckProductPhoto(ctx, e.tenant, e.tenant.String()+"/"+uuid.NewString()+".jpg"),
		// Postgres refuses NUL and invalid UTF-8 in text: these must not
		// become internal errors.
		"a path with NUL":          svc.CheckPaymentProof(ctx, e.tenant, proof.Path+"\x00"),
		"a path in invalid UTF-8":  svc.CheckProductPhoto(ctx, e.tenant, "\xff\xfe"),
		"a path of 10,000 letters": svc.CheckProductPhoto(ctx, e.tenant, strings.Repeat("a", 10000)),
	} {
		if !errors.Is(check, media.ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", name, check)
		}
	}
}

func TestPaymentProofURL(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	svc := e.owner()
	proof, err := svc.Upload(ctx, media.PurposePaymentProof, image(pngHead, 100))
	if err != nil {
		t.Fatal(err)
	}

	url, expires, err := svc.PaymentProofURL(ctx, e.tenant, proof.Path)
	if err != nil || !strings.HasSuffix(url, "/object/sign/payment-proofs/"+proof.Path+"?token=t") || !expires.Equal(now.Add(5*time.Minute)) {
		t.Errorf("PaymentProofURL() = %q, %v, %v; want a link to the private bucket for 5 minutes", url, expires, err)
	}
	if e.store.ttl != media.ProofURLTTL {
		t.Errorf("signed for %v, want %v", e.store.ttl, media.ProofURLTTL)
	}

	// A path outside the tenant is never signed.
	signed := len(e.store.signed)
	for _, path := range []string{uuid.NewString() + "/x.png", e.tenant.String() + "/../" + uuid.NewString() + "/x.png", "x.png", ""} {
		if _, _, err := svc.PaymentProofURL(ctx, e.tenant, path); !errors.Is(err, media.ErrNotFound) {
			t.Errorf("PaymentProofURL(%q) error = %v, want ErrNotFound", path, err)
		}
	}
	if len(e.store.signed) != signed {
		t.Errorf("signed %v, want nothing outside the tenant", e.store.signed[signed:])
	}

	e.store.err = errors.New("storage: HTTP 503")
	if _, _, err := svc.PaymentProofURL(ctx, e.tenant, proof.Path); !errors.Is(err, apperr.ErrUnavailable) {
		t.Errorf("Storage failing: error = %v, want unavailable", err)
	}
	unset := media.NewService(media.Deps{Repo: postgres.NewRepository(e.d), Clock: clock.NewFake(now)})
	if _, _, err := unset.PaymentProofURL(ctx, e.tenant, proof.Path); !errors.Is(err, media.ErrNotConfigured) {
		t.Errorf("no Storage: error = %v, want ErrNotConfigured", err)
	}
}
