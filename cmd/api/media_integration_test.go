//go:build integration

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	catalogv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/catalog/v1"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/catalog/v1/catalogv1connect"
	mediav1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/media/v1"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/media/v1/mediav1connect"
	ordersv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/orders/v1"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/orders/v1/ordersv1connect"
	"github.com/Zefanrakh/kue-preorder/internal/media"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

// memStore stands in for Supabase Storage: objects by "<bucket>/<path>".
// platform/storage tests the real client against a fake Storage API.
type memStore struct {
	mu      sync.Mutex
	objects map[string]string // content type
	down    bool
}

func (m *memStore) Put(_ context.Context, bucket, path, contentType string, _ []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return errors.New("storage: HTTP 503")
	}
	if m.objects == nil {
		m.objects = map[string]string{}
	}
	if _, ok := m.objects[bucket+"/"+path]; ok {
		return errors.New("storage: HTTP 409: the resource already exists")
	}
	m.objects[bucket+"/"+path] = contentType
	return nil
}

func (m *memStore) SignedURL(_ context.Context, bucket, path string, ttl time.Duration) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.objects[bucket+"/"+path]; !ok {
		return "", errors.New("storage: HTTP 400: Object not found")
	}
	return fmt.Sprintf("https://abc.supabase.co/storage/v1/object/sign/%s/%s?token=t%d", bucket, path, int(ttl/time.Second)), nil
}

func (m *memStore) list() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Sorted(maps.Keys(m.objects))
}

func (m *memStore) has(object, contentType string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.objects[object] == contentType
}

// jpeg is a JPEG as http.DetectContentType reads it, size bytes long.
func jpeg(size int) []byte {
	return append([]byte("\xff\xd8\xff\xe0"), bytes.Repeat([]byte{0}, size-4)...)
}

var png = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")

func (w *wired) media(t *testing.T, user uuid.UUID) mediav1connect.MediaServiceClient {
	t.Helper()
	return mediav1connect.NewMediaServiceClient(w.http, w.url, w.bearer(t, user, ""))
}

func upload(t *testing.T, client mediav1connect.MediaServiceClient, purpose mediav1.ImagePurpose, content []byte) (*mediav1.UploadImageResponse, error) {
	t.Helper()
	res, err := client.UploadImage(t.Context(), connect.NewRequest(&mediav1.UploadImageRequest{Purpose: purpose, Content: content}))
	if err != nil {
		return nil, err
	}
	return res.Msg, nil
}

// The owner uploads a product photo over the API and puts it on a product;
// the photo must be theirs and a product photo. Only the upload may be
// bigger than the API's usual 1 MiB.
func TestMedia_ProductPhoto(t *testing.T) {
	w := newWired(t)
	ctx := t.Context()
	owner, kitchen := uuid.New(), uuid.New()
	dbtest.AddStaff(t, w.d, dbtest.DefaultTenantID, owner, "owner")
	dbtest.AddStaff(t, w.d, dbtest.DefaultTenantID, kitchen, "kitchen")
	photos := w.media(t, owner)
	cms := catalogv1connect.NewCatalogAdminServiceClient(w.http, w.url, w.bearer(t, owner, ""))

	got, err := upload(t, photos, mediav1.ImagePurpose_IMAGE_PURPOSE_PRODUCT_PHOTO, jpeg(1000))
	noErr(t, err)
	if !strings.HasPrefix(got.GetPath(), dbtest.DefaultTenantID.String()+"/") || !strings.HasSuffix(got.GetPath(), ".jpg") ||
		got.GetContentType() != "image/jpeg" || got.GetSizeBytes() != 1000 {
		t.Errorf("UploadImage() = %v, want a .jpg under the tenant", got)
	}
	if !w.store.has("products/"+got.GetPath(), "image/jpeg") {
		t.Errorf("Storage holds %v, want the photo in the products bucket", w.store.list())
	}

	product, err := cms.CreateProduct(ctx, connect.NewRequest(&catalogv1.CreateProductRequest{Name: "Bolu", Slug: "bolu", ImagePath: got.GetPath()}))
	noErr(t, err)
	if product.Msg.GetProduct().GetImagePath() != got.GetPath() {
		t.Errorf("CreateProduct() image = %q, want %q", product.Msg.GetProduct().GetImagePath(), got.GetPath())
	}

	proof, err := upload(t, photos, mediav1.ImagePurpose_IMAGE_PURPOSE_PAYMENT_PROOF, png)
	noErr(t, err)
	for name, path := range map[string]string{"a payment proof": proof.GetPath(), "a made-up path": dbtest.DefaultTenantID.String() + "/" + uuid.NewString() + ".jpg"} {
		_, err := cms.UpdateProduct(ctx, connect.NewRequest(&catalogv1.UpdateProductRequest{
			Id: product.Msg.GetProduct().GetId(), Name: "Bolu", Slug: "bolu", ImagePath: path,
		}))
		if code(err) != connect.CodeInvalidArgument || fieldError(err, "image_path") == "" {
			t.Errorf("UpdateProduct(%s) error = %v, want InvalidArgument on image_path", name, err)
		}
	}

	refusals := map[string]struct {
		client  mediav1connect.MediaServiceClient
		purpose mediav1.ImagePurpose
		content []byte
		code    connect.Code
		field   string
	}{
		"kitchen":           {w.media(t, kitchen), mediav1.ImagePurpose_IMAGE_PURPOSE_PRODUCT_PHOTO, jpeg(100), connect.CodePermissionDenied, ""},
		"customer":          {mediav1connect.NewMediaServiceClient(w.http, w.url, w.bearer(t, uuid.New(), "6281234567890")), mediav1.ImagePurpose_IMAGE_PURPOSE_PRODUCT_PHOTO, jpeg(100), connect.CodePermissionDenied, ""},
		"anonymous":         {mediav1connect.NewMediaServiceClient(w.http, w.url), mediav1.ImagePurpose_IMAGE_PURPOSE_PRODUCT_PHOTO, jpeg(100), connect.CodeUnauthenticated, ""},
		"a GIF":             {photos, mediav1.ImagePurpose_IMAGE_PURPOSE_PRODUCT_PHOTO, []byte("GIF89a\x01\x00\x01\x00"), connect.CodeInvalidArgument, "content"},
		"no purpose":        {photos, mediav1.ImagePurpose_IMAGE_PURPOSE_UNSPECIFIED, jpeg(100), connect.CodeInvalidArgument, "purpose"},
		"one byte too many": {photos, mediav1.ImagePurpose_IMAGE_PURPOSE_PRODUCT_PHOTO, jpeg(media.MaxImageBytes + 1), connect.CodeInvalidArgument, "content"},
		"far too big":       {photos, mediav1.ImagePurpose_IMAGE_PURPOSE_PRODUCT_PHOTO, jpeg(6 << 20), connect.CodeResourceExhausted, ""},
	}
	for name, tt := range refusals {
		_, err := upload(t, tt.client, tt.purpose, tt.content)
		if code(err) != tt.code || (tt.field != "" && fieldError(err, tt.field) == "") {
			t.Errorf("%s: error = %v, want %v on %q", name, err, tt.code, tt.field)
		}
	}
	if _, err := upload(t, photos, mediav1.ImagePurpose_IMAGE_PURPOSE_PRODUCT_PHOTO, jpeg(media.MaxImageBytes)); err != nil {
		t.Errorf("a photo of exactly 5 MiB: error = %v, want it stored", err)
	}

	// The bigger bound is the upload's alone.
	if _, err := cms.CreateProduct(ctx, connect.NewRequest(&catalogv1.CreateProductRequest{
		Name: "Lapis", Slug: "lapis", Description: strings.Repeat("a", 2<<20),
	})); code(err) != connect.CodeResourceExhausted {
		t.Errorf("CreateProduct(2 MiB) code = %v, want ResourceExhausted", code(err))
	}

	// Storage down: the owner is told to try again, and nothing is recorded.
	var before int
	noErr(t, w.d.Pool().QueryRow(ctx, "select count(*) from uploads").Scan(&before))
	w.store.mu.Lock()
	w.store.down = true
	w.store.mu.Unlock()
	if _, err := upload(t, photos, mediav1.ImagePurpose_IMAGE_PURPOSE_PRODUCT_PHOTO, jpeg(100)); code(err) != connect.CodeUnavailable {
		t.Errorf("Storage down: code = %v, want Unavailable", code(err))
	}
	var after int
	noErr(t, w.d.Pool().QueryRow(ctx, "select count(*) from uploads").Scan(&after))
	if before != 3 || after != before {
		t.Errorf("uploads recorded: %d before, %d after Storage failed; want 3 and no change", before, after)
	}
}

// A manual payment carries a photo of its proof, which staff open through a
// link that works for five minutes; customers never see it.
func TestOrderAdmin_PaymentProofPhoto(t *testing.T) {
	w := newWired(t)
	ctx := t.Context()
	placed, sari := w.placed(t, 8) // a DP of 80,000
	other, _ := w.placed(t, 9)
	owner, ownerID := w.staff(t, "owner")
	kitchen, _ := w.staff(t, "kitchen")
	photos := w.media(t, ownerID)

	proof, err := upload(t, photos, mediav1.ImagePurpose_IMAGE_PURPOSE_PAYMENT_PROOF, png)
	noErr(t, err)
	productPhoto, err := upload(t, photos, mediav1.ImagePurpose_IMAGE_PURPOSE_PRODUCT_PHOTO, jpeg(100))
	noErr(t, err)
	if !w.store.has("payment-proofs/"+proof.GetPath(), "image/png") {
		t.Errorf("Storage holds %v, want the proof in the private bucket", w.store.list())
	}

	w.clock.Advance(time.Minute) // the ledger lists payments by when they were made
	pay := func(path string) (*connect.Response[ordersv1.RecordManualPaymentResponse], error) {
		return owner.RecordManualPayment(ctx, connect.NewRequest(&ordersv1.RecordManualPaymentRequest{
			Code: placed.GetCode(), AmountIdr: 80000, Reference: "BCA 0412", Note: "Transfer langsung", ProofPath: path,
		}))
	}
	for name, path := range map[string]string{"a product photo": productPhoto.GetPath(), "a made-up path": "../x.png"} {
		if _, err := pay(path); code(err) != connect.CodeInvalidArgument || fieldError(err, "proof_path") == "" {
			t.Errorf("proof %s: error = %v, want InvalidArgument on proof_path", name, err)
		}
	}

	res, err := pay(proof.GetPath())
	noErr(t, err)
	ps := res.Msg.GetOrder().GetPayments()
	if len(ps) != 2 || ps[1].GetManual().GetProofPath() != proof.GetPath() {
		t.Fatalf("payments = %v, want the manual DP with its photo", ps)
	}
	dp, invoice := ps[1].GetId(), ps[0].GetId()

	var audited string
	noErr(t, w.d.Pool().QueryRow(ctx, `select after->>'proof_path' from audit_log where action = 'orders.payment.recorded_manually' and entity_id = $1`,
		uuid.MustParse(placed.GetId())).Scan(&audited))
	if audited != proof.GetPath() {
		t.Errorf("audit proof_path = %q, want %q", audited, proof.GetPath())
	}

	mine, err := sari.GetMyOrder(ctx, connect.NewRequest(&ordersv1.GetMyOrderRequest{Code: placed.GetCode()}))
	noErr(t, err)
	for _, p := range mine.Msg.GetOrder().GetPayments() {
		if p.GetManual() != nil {
			t.Errorf("customer sees %v, want no proof", p)
		}
	}

	link, err := kitchen.GetPaymentProofUrl(ctx, connect.NewRequest(&ordersv1.GetPaymentProofUrlRequest{Code: placed.GetCode(), PaymentId: dp}))
	noErr(t, err)
	if want := "/object/sign/payment-proofs/" + proof.GetPath() + "?token=t300"; !strings.HasSuffix(link.Msg.GetUrl(), want) ||
		!link.Msg.GetExpiresAt().AsTime().Equal(w.clock.Now().Add(5*time.Minute)) {
		t.Errorf("GetPaymentProofUrl() = %v, want a 5-minute link ending in %s", link.Msg, want)
	}

	refusals := map[string]struct {
		client ordersv1connect.OrderAdminServiceClient
		req    *ordersv1.GetPaymentProofUrlRequest
		code   connect.Code
	}{
		"customer":           {ordersv1connect.NewOrderAdminServiceClient(w.http, w.url, w.bearer(t, uuid.New(), "6281234567890")), &ordersv1.GetPaymentProofUrlRequest{Code: placed.GetCode(), PaymentId: dp}, connect.CodePermissionDenied},
		"a payment no photo": {owner, &ordersv1.GetPaymentProofUrlRequest{Code: placed.GetCode(), PaymentId: invoice}, connect.CodeNotFound},
		"another order":      {owner, &ordersv1.GetPaymentProofUrlRequest{Code: other.GetCode(), PaymentId: dp}, connect.CodeNotFound},
		"an unknown payment": {owner, &ordersv1.GetPaymentProofUrlRequest{Code: placed.GetCode(), PaymentId: uuid.NewString()}, connect.CodeNotFound},
		"a malformed id":     {owner, &ordersv1.GetPaymentProofUrlRequest{Code: placed.GetCode(), PaymentId: "x"}, connect.CodeInvalidArgument},
	}
	for name, tt := range refusals {
		if _, err := tt.client.GetPaymentProofUrl(ctx, connect.NewRequest(tt.req)); code(err) != tt.code {
			t.Errorf("%s: code = %v, want %v", name, code(err), tt.code)
		}
	}
}
