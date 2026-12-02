package connect

import (
	"context"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	catalogv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/catalog/v1"
	"github.com/Zefanrakh/kue-preorder/internal/catalog"
)

// GetShopProfileSettings implements catalogv1connect.CatalogAdminServiceHandler.
func (h *Handler) GetShopProfileSettings(ctx context.Context, _ *connect.Request[catalogv1.GetShopProfileSettingsRequest]) (*connect.Response[catalogv1.GetShopProfileSettingsResponse], error) {
	p, err := h.svc.ShopProfile(ctx)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return connect.NewResponse(&catalogv1.GetShopProfileSettingsResponse{Profile: shopProfileToProto(p)}), nil
}

// UpdateShopProfileSettings implements catalogv1connect.CatalogAdminServiceHandler.
func (h *Handler) UpdateShopProfileSettings(ctx context.Context, req *connect.Request[catalogv1.UpdateShopProfileSettingsRequest]) (*connect.Response[catalogv1.UpdateShopProfileSettingsResponse], error) {
	m := req.Msg
	p, err := h.svc.UpdateShopProfile(ctx, catalog.ShopProfileInput{
		Story: m.GetStory(), Address: m.GetAddress(), MapsURL: m.GetMapsUrl(), WhatsAppPhone: m.GetWhatsappPhone(),
	})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return connect.NewResponse(&catalogv1.UpdateShopProfileSettingsResponse{Profile: shopProfileToProto(p)}), nil
}

// GetShopProfile implements catalogv1connect.StorefrontServiceHandler.
func (h *StorefrontHandler) GetShopProfile(ctx context.Context, _ *connect.Request[catalogv1.GetShopProfileRequest]) (*connect.Response[catalogv1.GetShopProfileResponse], error) {
	p, err := h.shop.Profile(ctx)
	if err != nil {
		return nil, connectError(ctx, h.logger, err)
	}
	return connect.NewResponse(&catalogv1.GetShopProfileResponse{Profile: shopProfileToProto(p)}), nil
}

func shopProfileToProto(p catalog.ShopProfile) *catalogv1.ShopProfile {
	out := &catalogv1.ShopProfile{
		Story: p.Story, Address: p.Address, MapsUrl: p.MapsURL, WhatsappPhone: p.WhatsAppPhone, WhatsappUrl: p.WhatsAppURL(),
	}
	if !p.UpdatedAt.IsZero() {
		out.UpdatedAt = timestamppb.New(p.UpdatedAt)
	}
	return out
}
