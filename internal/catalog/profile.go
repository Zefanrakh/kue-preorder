package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
)

// ShopProfile is what the storefront tells customers about the shop
// (docs/screens.md B1, B7): its story, where to pick up, a map, and the
// WhatsApp number to reach it at. Every field is empty until the owner fills
// it in.
type ShopProfile struct {
	Story         string // one paragraph for the home page, plain text
	Address       string
	MapsURL       string // https only; empty when unset
	WhatsAppPhone string // E.164; empty when unset
	// UpdatedAt is zero until the profile is first saved.
	UpdatedAt time.Time
}

// WhatsAppURL is the link that opens a chat with the shop, such as
// https://wa.me/6281234567890; empty without a number.
func (p ShopProfile) WhatsAppURL() string {
	if p.WhatsAppPhone == "" {
		return ""
	}
	return "https://wa.me/" + strings.TrimPrefix(p.WhatsAppPhone, "+")
}

// ShopProfileInput holds the editable fields of the profile. Each may be
// empty.
type ShopProfileInput struct {
	Story, Address, MapsURL, WhatsAppPhone string
}

// Limits of the profile, in characters, as the database checks them too.
const (
	maxStory   = 1000
	maxAddress = 300
	maxMapsURL = 500
)

func (in ShopProfileInput) normalize() ShopProfileInput {
	in.Story = plainText(in.Story)
	in.Address = plainText(in.Address)
	in.MapsURL = strings.TrimSpace(in.MapsURL)
	in.WhatsAppPhone = normalizePhone(in.WhatsAppPhone)
	return in
}

// plainText trims s and drops NUL characters, which Postgres text cannot
// hold: a pasted one would otherwise fail the save as an internal error.
func plainText(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "\x00", ""))
}

func (in ShopProfileInput) validate() error {
	f := fields{}
	f.Check(utf8.RuneCountInString(in.Story) <= maxStory, "story", "Cerita toko paling panjang 1000 karakter.")
	f.Check(utf8.RuneCountInString(in.Address) <= maxAddress, "address", "Alamat paling panjang 300 karakter.")
	f.Check(utf8.RuneCountInString(in.MapsURL) <= maxMapsURL, "maps_url", "Tautan peta paling panjang 500 karakter.")
	f.Check(in.MapsURL == "" || linkable(in.MapsURL), "maps_url", "Tautan peta harus alamat https://, misalnya dari Google Maps.")
	f.Check(in.WhatsAppPhone == "" || e164Pattern.MatchString(in.WhatsAppPhone), "whatsapp_phone", "Nomor WhatsApp tidak valid, misalnya 0812 3456 789.")
	return f.Err()
}

// linkable reports whether s is an https link customers may be sent to: a
// host name (not only a port, as in https://:443) and no user name, so it
// cannot pass for another site (https://maps.google.com@example.com).
func linkable(s string) bool {
	if !strings.HasPrefix(s, "https://") {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Hostname() != "" && u.User == nil
}

// ShopProfile returns the shop's profile, empty until the owner first saves
// it. Staff only.
func (s *Service) ShopProfile(ctx context.Context) (ShopProfile, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleShopProfile, identity.ActionRead)
	if err != nil {
		return ShopProfile{}, err
	}
	return shopProfile(ctx, s.repo, p.TenantID)
}

// UpdateShopProfile replaces the shop's profile. Owners only, with a
// second factor.
func (s *Service) UpdateShopProfile(ctx context.Context, in ShopProfileInput) (ShopProfile, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleShopProfile, identity.ActionUpdate)
	if err != nil {
		return ShopProfile{}, err
	}
	in = in.normalize()
	if err := in.validate(); err != nil {
		return ShopProfile{}, err
	}
	saved, err := s.repo.SaveShopProfile(ctx, p.TenantID, in, s.clock.Now())
	if err != nil {
		return ShopProfile{}, fmt.Errorf("save shop profile: %w", err)
	}
	return saved, nil
}

// Profile returns the shop's profile, empty until the owner first saves it.
func (s *Storefront) Profile(ctx context.Context) (ShopProfile, error) {
	return shopProfile(ctx, s.repo, s.tenants.TenantID(ctx))
}

func shopProfile(ctx context.Context, repo Repository, tenant uuid.UUID) (ShopProfile, error) {
	p, err := repo.ShopProfile(ctx, tenant)
	switch {
	case errors.Is(err, ErrNotFound):
		return ShopProfile{}, nil
	case err != nil:
		return ShopProfile{}, fmt.Errorf("read shop profile: %w", err)
	}
	return p, nil
}
