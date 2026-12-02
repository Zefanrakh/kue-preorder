//go:build integration

package connect_test

import (
	"net/http"
	"testing"

	"connectrpc.com/connect"

	catalogv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/catalog/v1"
	"github.com/Zefanrakh/kue-preorder/internal/identity"
)

// The owner fills in the shop's profile in the CMS; the storefront shows it
// to anyone, with a WhatsApp link ready to open.
func TestShopProfileAPI(t *testing.T) {
	s := newServer(t)
	ctx := t.Context()
	boss, cook := s.as(t, identity.RoleOwner), s.as(t, identity.RoleKitchen)
	anonymous := s.shop("")

	empty := call(t, anonymous.GetShopProfile, &catalogv1.GetShopProfileRequest{}).GetProfile()
	if s.lastMethod() != http.MethodGet {
		t.Errorf("request method = %s, want GET: storefront reads must be cacheable", s.lastMethod())
	}
	if empty.GetStory() != "" || empty.GetWhatsappUrl() != "" || empty.GetUpdatedAt() != nil {
		t.Errorf("GetShopProfile() before saving = %v, want empty", empty)
	}

	_, err := boss.UpdateShopProfileSettings(ctx, connect.NewRequest(&catalogv1.UpdateShopProfileSettingsRequest{
		MapsUrl: "http://maps.google.com", WhatsappPhone: "0812-abc",
	}))
	if got := fieldErrors(t, err, connect.CodeInvalidArgument); got["maps_url"] == "" || got["whatsapp_phone"] == "" {
		t.Errorf("fields = %v, want maps_url and whatsapp_phone", got)
	}
	_, err = cook.UpdateShopProfileSettings(ctx, connect.NewRequest(&catalogv1.UpdateShopProfileSettingsRequest{Story: "Kue rumahan."}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("kitchen UpdateShopProfileSettings() code = %v, want PermissionDenied", connect.CodeOf(err))
	}

	saved := call(t, boss.UpdateShopProfileSettings, &catalogv1.UpdateShopProfileSettingsRequest{
		Story: "Kue rumahan sejak 1998.", Address: "Jl. Melati 5, Bandung",
		MapsUrl: "https://maps.app.goo.gl/abc123", WhatsappPhone: "0812-3456-789",
	}).GetProfile()
	if saved.GetWhatsappPhone() != "+628123456789" || saved.GetWhatsappUrl() != "https://wa.me/628123456789" || !saved.GetUpdatedAt().AsTime().Equal(now) {
		t.Errorf("UpdateShopProfileSettings() = %v", saved)
	}
	if got := call(t, cook.GetShopProfileSettings, &catalogv1.GetShopProfileSettingsRequest{}).GetProfile(); got.GetAddress() != "Jl. Melati 5, Bandung" {
		t.Errorf("kitchen GetShopProfileSettings() = %v, want the saved profile", got)
	}
	public := call(t, anonymous.GetShopProfile, &catalogv1.GetShopProfileRequest{}).GetProfile()
	if public.GetStory() != "Kue rumahan sejak 1998." || public.GetMapsUrl() != "https://maps.app.goo.gl/abc123" || public.GetWhatsappUrl() != "https://wa.me/628123456789" {
		t.Errorf("GetShopProfile() = %v, want the saved profile", public)
	}
}
