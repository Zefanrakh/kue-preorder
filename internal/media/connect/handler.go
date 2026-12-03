// Package connect serves kuepreorder.media.v1 over Connect.
package connect

import (
	"context"
	"log/slog"

	"connectrpc.com/connect"

	mediav1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/media/v1"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/media/v1/mediav1connect"
	"github.com/Zefanrakh/kue-preorder/internal/media"
	"github.com/Zefanrakh/kue-preorder/internal/platform/rpcerr"
)

// MaxRequestBytes bounds one UploadImage message: the largest photo in the
// JSON codec, where bytes are base64 and a third larger (connect-web's
// default), plus room for the other fields. The service itself refuses a
// photo over media.MaxImageBytes with a field error, whatever the codec. The
// API's other services keep their own, smaller bound.
const MaxRequestBytes = media.MaxImageBytes*4/3 + 64<<10

// Handler serves kuepreorder.media.v1.MediaService.
type Handler struct {
	svc    *media.Service
	logger *slog.Logger
}

var _ mediav1connect.MediaServiceHandler = (*Handler)(nil)

// NewHandler returns a handler backed by svc.
func NewHandler(svc *media.Service, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: logger}
}

// UploadImage implements mediav1connect.MediaServiceHandler.
func (h *Handler) UploadImage(ctx context.Context, req *connect.Request[mediav1.UploadImageRequest]) (*connect.Response[mediav1.UploadImageResponse], error) {
	u, err := h.svc.Upload(ctx, purposeFromProto(req.Msg.GetPurpose()), req.Msg.GetContent())
	if err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	return connect.NewResponse(&mediav1.UploadImageResponse{
		Path: u.Path, ContentType: u.ContentType, SizeBytes: int64(u.SizeBytes),
	}), nil
}

// purposeFromProto maps an unspecified or unknown purpose to "".
func purposeFromProto(p mediav1.ImagePurpose) media.Purpose {
	switch p {
	case mediav1.ImagePurpose_IMAGE_PURPOSE_PRODUCT_PHOTO:
		return media.PurposeProductPhoto
	case mediav1.ImagePurpose_IMAGE_PURPOSE_PAYMENT_PROOF:
		return media.PurposePaymentProof
	default:
		return ""
	}
}
