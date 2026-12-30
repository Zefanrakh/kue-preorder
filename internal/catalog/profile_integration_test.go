//go:build integration

package catalog_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/catalog"
	"github.com/Zefanrakh/kue-preorder/internal/catalog/postgres"
	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

// The owner writes the shop's profile, staff read it, and the storefront
// shows it to anyone; before it is saved everyone sees an empty one.
func TestShopProfile(t *testing.T) {
	d := dbtest.New(t)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	boss, cook := owner(tenant).service(d), kitchen(tenant).service(d)
	shop := catalog.NewStorefront(postgres.NewRepository(d), tenantOf(tenant))

	for name, read := range map[string]func() (catalog.ShopProfile, error){
		"kitchen": func() (catalog.ShopProfile, error) { return cook.ShopProfile(ctx) },
		"public":  func() (catalog.ShopProfile, error) { return shop.Profile(ctx) },
	} {
		if p, err := read(); err != nil || p != (catalog.ShopProfile{}) {
			t.Errorf("%s before saving: %+v, %v; want an empty profile", name, p, err)
		}
	}

	saved, err := boss.UpdateShopProfile(ctx, catalog.ShopProfileInput{
		Story: "Kue rumahan sejak 1998.", Address: "Jl. Melati 5, Bandung",
		MapsURL: "https://maps.app.goo.gl/abc123", WhatsAppPhone: "0812-3456-789",
	})
	noErr(t, err)
	if saved.WhatsAppPhone != "+628123456789" || !saved.UpdatedAt.Equal(now) || saved.Story != "Kue rumahan sejak 1998." {
		t.Errorf("UpdateShopProfile() = %+v", saved)
	}
	for name, read := range map[string]func() (catalog.ShopProfile, error){
		"kitchen": func() (catalog.ShopProfile, error) { return cook.ShopProfile(ctx) },
		"public":  func() (catalog.ShopProfile, error) { return shop.Profile(ctx) },
	} {
		if p, err := read(); err != nil || !p.UpdatedAt.Equal(saved.UpdatedAt) || p.Address != saved.Address || p.MapsURL != saved.MapsURL || p.WhatsAppPhone != saved.WhatsAppPhone {
			t.Errorf("%s after saving: %+v, %v; want %+v", name, p, err, saved)
		}
	}

	// Saving again an hour later replaces the whole profile, emptied fields
	// too, and records the new time.
	later := now.Add(time.Hour)
	bossLater := catalog.NewService(postgres.NewRepository(d), principals{p: identity.Principal{
		AuthUserID: uuid.New(), TenantID: tenant, Roles: []identity.Role{identity.RoleOwner}, MFA: true,
	}}, photos{d}, d, clock.NewFake(later))
	again, err := bossLater.UpdateShopProfile(ctx, catalog.ShopProfileInput{Story: "Cerita baru."})
	noErr(t, err)
	if !again.UpdatedAt.Equal(later) || again.MapsURL != "" {
		t.Errorf("second save = %+v, want only the new story at %s", again, later)
	}
	if p, _ := shop.Profile(ctx); p.Story != "Cerita baru." || p.Address != "" || p.WhatsAppPhone != "" || !p.UpdatedAt.Equal(later) {
		t.Errorf("after the second save: %+v, want only the new story, updated at %s", p, later)
	}
	var created time.Time
	noErr(t, d.Pool().QueryRow(ctx, "select created_at from shop_profiles where tenant_id = $1", tenant).Scan(&created))
	if !created.Equal(now) {
		t.Errorf("created_at = %s after the second save, want the first save's %s", created, now)
	}

	// Another tenant has its own, still empty.
	other := dbtest.CreateTenant(t, d, "Toko Lain")
	if p, err := catalog.NewStorefront(postgres.NewRepository(d), tenantOf(other)).Profile(ctx); err != nil || p != (catalog.ShopProfile{}) {
		t.Errorf("another tenant's profile = %+v, %v; want empty", p, err)
	}
}

func TestShopProfile_Authorization(t *testing.T) {
	d := dbtest.New(t)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	in := catalog.ShopProfileInput{Story: "Kue rumahan."}

	if _, err := kitchen(tenant).service(d).UpdateShopProfile(ctx, in); !errors.Is(err, catalog.ErrForbidden) {
		t.Errorf("kitchen UpdateShopProfile() error = %v, want ErrForbidden: the profile is the owner's", err)
	}
	if _, err := customer(tenant).service(d).ShopProfile(ctx); !errors.Is(err, catalog.ErrForbidden) {
		t.Errorf("customer ShopProfile() error = %v, want ErrForbidden: customers read the storefront", err)
	}
	if _, err := anonymous(d).UpdateShopProfile(ctx, in); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Errorf("anonymous UpdateShopProfile() error = %v, want ErrUnauthenticated", err)
	}
	_, err := owner(tenant).service(d).UpdateShopProfile(ctx, catalog.ShopProfileInput{MapsURL: "http://maps.google.com"})
	if fields, _ := validationFields(t, err); fields["maps_url"] == "" {
		t.Errorf("an http map link: fields = %v, want maps_url", fields)
	}
	if p, _ := owner(tenant).service(d).ShopProfile(ctx); p != (catalog.ShopProfile{}) {
		t.Errorf("profile = %+v after refused saves, want still empty", p)
	}
}
