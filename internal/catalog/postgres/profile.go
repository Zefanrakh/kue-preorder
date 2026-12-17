package postgres

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/catalog"
)

// ShopProfile implements catalog.Repository.
func (r *Repository) ShopProfile(ctx context.Context, tenantID uuid.UUID) (catalog.ShopProfile, error) {
	row, err := r.q(ctx).GetShopProfile(ctx, tenantID)
	return mapRow(row, err, toShopProfile)
}

// SaveShopProfile implements catalog.Repository.
func (r *Repository) SaveShopProfile(ctx context.Context, tenantID uuid.UUID, in catalog.ShopProfileInput, at time.Time) (catalog.ShopProfile, error) {
	row, err := r.q(ctx).UpsertShopProfile(ctx, UpsertShopProfileParams{
		TenantID: tenantID, Story: in.Story, Address: in.Address, MapsUrl: in.MapsURL, WhatsappPhone: in.WhatsAppPhone, Now: at,
	})
	return mapRow(row, err, toShopProfile)
}

func toShopProfile(p ShopProfile) catalog.ShopProfile {
	return catalog.ShopProfile{
		Story: p.Story, Address: p.Address, MapsURL: p.MapsUrl, WhatsAppPhone: p.WhatsappPhone, UpdatedAt: p.UpdatedAt,
	}
}
