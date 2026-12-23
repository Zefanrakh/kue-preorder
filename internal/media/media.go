// Package media keeps the shop's photos in Supabase Storage
// (docs/architecture.md §9.10, ADR 0002): product photos, which the
// storefront shows to everyone, and photos of manual payment proofs, which
// only staff open.
//
// Photos go through the API, never from the browser to Storage: the server
// decides who may upload, reads the type from the bytes, bounds the size,
// and makes the path. Every upload is recorded, and other modules accept a
// path only when it names an upload of the caller's tenant with the fitting
// purpose (CheckProductPhoto, CheckPaymentProof).
package media

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
)

// Purpose says what a photo is for, and so which bucket holds it.
type Purpose string

// The purposes of a photo.
const (
	// PurposeProductPhoto is shown on the storefront: bucket "products",
	// readable by anyone.
	PurposeProductPhoto Purpose = "product_photo"
	// PurposePaymentProof is a photo of a manual payment's proof: bucket
	// "payment-proofs", private, opened through a short signed URL.
	PurposePaymentProof Purpose = "payment_proof"
)

// The buckets in Supabase Storage. Both are set up by hand (README).
const (
	BucketProducts      = "products"
	BucketPaymentProofs = "payment-proofs"
)

// cacheControl is how long a browser or CDN may keep a photo of purpose
// p. Paths are never reused, so a product photo may be kept for a year. A
// payment proof can show bank details and is opened on shared kitchen
// devices, so it must never be kept. Storage does not send this value on a
// signed link, though: whoever opens the link has to fetch it with
// cache "no-store" (§9.10, ADR 0003).
func (p Purpose) cacheControl() string {
	if p == PurposePaymentProof {
		return "no-store"
	}
	return "max-age=31536000"
}

// Bucket is where photos of purpose p are kept.
func (p Purpose) Bucket() string {
	if p == PurposePaymentProof {
		return BucketPaymentProofs
	}
	return BucketProducts
}

func (p Purpose) valid() bool { return p == PurposeProductPhoto || p == PurposePaymentProof }

const (
	// MaxImageBytes bounds one photo. The CMS shrinks photos before
	// uploading, so a real one is far smaller.
	MaxImageBytes = 5 << 20
	// ProofURLTTL is how long a signed link to a payment proof works.
	ProofURLTTL = 5 * time.Minute
	// maxPathBytes is longer than any path Upload makes.
	maxPathBytes = 100
)

// extensions are the accepted types, as http.DetectContentType names them,
// with the extension their paths get. SVG is not among them: it can carry
// scripts.
var extensions = map[string]string{
	"image/jpeg": "jpg",
	"image/png":  "png",
	"image/webp": "webp",
}

// Errors.
var (
	ErrForbidden = apperr.ErrForbidden
	ErrNotFound  = apperr.ErrNotFound
	// ErrNotConfigured means the server has no Storage key (§28): uploads and
	// signed links are unavailable until it is set.
	ErrNotConfigured = fmt.Errorf("%w: storage is not configured (SUPABASE_SECRET_KEY)", apperr.ErrUnavailable)
)

// Upload is a photo the owner uploaded.
type Upload struct {
	Purpose     Purpose
	Path        string // in Purpose.Bucket(): <tenant_id>/<uuid>.<ext>
	ContentType string // read from the bytes
	SizeBytes   int
	UploadedBy  uuid.UUID
	CreatedAt   time.Time
}

// Store holds the bytes: Supabase Storage in production
// (platform/storage.Client).
type Store interface {
	// Put stores a new object with cacheControl, which a signed link does
	// not carry; a path that exists already is an error.
	Put(ctx context.Context, bucket, path, contentType, cacheControl string, body []byte) error
	// SignedURL returns a link that opens a private object for ttl.
	SignedURL(ctx context.Context, bucket, path string, ttl time.Duration) (string, error)
	// Delete removes an object; one already gone is no error (#96).
	Delete(ctx context.Context, bucket, path string) error
}

// Repository records the uploads.
type Repository interface {
	AddUpload(ctx context.Context, tenantID uuid.UUID, u Upload) error
	// LockUpload reports whether the upload exists and is not deleted, and
	// holds its row until the caller's transaction ends, so the cleanup
	// cannot delete it meanwhile; it clears the upload's unreferenced mark
	// (#96).
	LockUpload(ctx context.Context, tenantID uuid.UUID, purpose Purpose, path string) (bool, error)
}

// Principals tells who is calling; identity.Service implements it.
type Principals interface {
	Principal(ctx context.Context) (identity.Principal, error)
}

// Deps are what Service works with. Store may be nil when Storage is not
// configured; uploads then fail with ErrNotConfigured.
type Deps struct {
	Repo       Repository
	Store      Store
	Principals Principals
	Clock      clock.Clock
}

// Service uploads photos and vouches for them to other modules.
type Service struct {
	repo       Repository
	store      Store
	principals Principals
	clock      clock.Clock
}

// NewService returns a Service over d.
func NewService(d Deps) *Service {
	return &Service{repo: d.Repo, store: d.Store, principals: d.Principals, clock: d.Clock}
}

// Upload stores a photo for purpose and records it. The type is read from
// the bytes: JPEG, PNG, or WebP, of at most MaxImageBytes. The path is new
// every time, so an upload never replaces another. Owners only: the CMS
// screens that upload (C2, C3) are theirs.
//
// The bytes are stored first and recorded after. If recording fails, the
// object stays in Storage unused, which costs a little space and nothing
// else; the reverse would leave a recorded path with no photo behind it.
func (s *Service) Upload(ctx context.Context, purpose Purpose, content []byte) (Upload, error) {
	p, err := s.principals.Principal(ctx)
	if err != nil {
		return Upload{}, err
	}
	if !p.HasRole(identity.RoleOwner) {
		return Upload{}, ErrForbidden
	}
	contentType := http.DetectContentType(content)
	ext, known := extensions[contentType]
	v := apperr.Fields{}
	v.Check(purpose.valid(), "purpose", "Pilih untuk apa foto ini.")
	switch {
	case len(content) == 0:
		v.Check(false, "content", "Pilih fotonya.")
	case len(content) > MaxImageBytes:
		v.Check(false, "content", "Foto paling besar 5 MB.")
	default:
		v.Check(known, "content", "Foto harus berformat JPEG, PNG, atau WebP.")
	}
	if err := v.Err(); err != nil {
		return Upload{}, err
	}
	if s.store == nil {
		return Upload{}, ErrNotConfigured
	}
	u := Upload{
		Purpose:     purpose,
		Path:        p.TenantID.String() + "/" + uuid.NewString() + "." + ext,
		ContentType: contentType,
		SizeBytes:   len(content),
		UploadedBy:  p.AuthUserID,
		CreatedAt:   s.clock.Now(),
	}
	if err := s.store.Put(ctx, purpose.Bucket(), u.Path, contentType, purpose.cacheControl(), content); err != nil {
		return Upload{}, fmt.Errorf("%w: store %s/%s: %w", apperr.ErrUnavailable, purpose.Bucket(), u.Path, err)
	}
	if err := s.repo.AddUpload(ctx, p.TenantID, u); err != nil {
		return Upload{}, fmt.Errorf("record upload %s/%s: %w", purpose.Bucket(), u.Path, err)
	}
	return u, nil
}

// CheckProductPhoto returns nil when path is a product photo uploaded to
// tenantID and not deleted, and ErrNotFound otherwise. The caller has
// authorized the request, and calls it in the transaction that writes the
// path: the upload stays held until that ends, so the cleanup never deletes
// a photo being put to use (#96).
func (s *Service) CheckProductPhoto(ctx context.Context, tenantID uuid.UUID, path string) error {
	return s.check(ctx, tenantID, PurposeProductPhoto, path)
}

// CheckPaymentProof returns nil when path is a payment proof uploaded to
// tenantID and not deleted, and ErrNotFound otherwise. Like
// CheckProductPhoto, it belongs in the transaction that writes the path.
func (s *Service) CheckPaymentProof(ctx context.Context, tenantID uuid.UUID, path string) error {
	return s.check(ctx, tenantID, PurposePaymentProof, path)
}

func (s *Service) check(ctx context.Context, tenantID uuid.UUID, purpose Purpose, path string) error {
	if len(path) > maxPathBytes || !utf8.ValidString(path) || strings.ContainsRune(path, 0) {
		// Postgres refuses NUL and invalid UTF-8 in text; no upload has them.
		return ErrNotFound
	}
	ok, err := s.repo.LockUpload(ctx, tenantID, purpose, path)
	if err != nil {
		return fmt.Errorf("check upload %s: %w", path, err)
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

// PaymentProofURL returns a link that opens the payment proof at path for
// ProofURLTTL, and when it stops working. The caller has authorized the
// request and read path from a payment of tenantID; a path outside that
// tenant is ErrNotFound all the same.
func (s *Service) PaymentProofURL(ctx context.Context, tenantID uuid.UUID, path string) (string, time.Time, error) {
	if !strings.HasPrefix(path, tenantID.String()+"/") || slices.Contains(strings.Split(path, "/"), "..") {
		return "", time.Time{}, ErrNotFound
	}
	if s.store == nil {
		return "", time.Time{}, ErrNotConfigured
	}
	expires := s.clock.Now().Add(ProofURLTTL)
	url, err := s.store.SignedURL(ctx, BucketPaymentProofs, path, ProofURLTTL)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("%w: sign %s/%s: %w", apperr.ErrUnavailable, BucketPaymentProofs, path, err)
	}
	return url, expires, nil
}
