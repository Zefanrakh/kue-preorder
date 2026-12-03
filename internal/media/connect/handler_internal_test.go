package connect

import (
	"testing"

	mediav1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/media/v1"
	"github.com/Zefanrakh/kue-preorder/internal/media"
)

func TestPurposeFromProto(t *testing.T) {
	tests := map[mediav1.ImagePurpose]media.Purpose{
		mediav1.ImagePurpose_IMAGE_PURPOSE_PRODUCT_PHOTO: media.PurposeProductPhoto,
		mediav1.ImagePurpose_IMAGE_PURPOSE_PAYMENT_PROOF: media.PurposePaymentProof,
		mediav1.ImagePurpose_IMAGE_PURPOSE_UNSPECIFIED:   "",
		mediav1.ImagePurpose(99):                         "", // a value from a newer client
	}
	for in, want := range tests {
		if got := purposeFromProto(in); got != want {
			t.Errorf("purposeFromProto(%v) = %q, want %q", in, got, want)
		}
	}
}
