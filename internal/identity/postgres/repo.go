package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db"
)

// Repository implements identity.Repository on the sqlc queries.
type Repository struct {
	db *db.DB
}

var _ identity.Repository = (*Repository)(nil)

// NewRepository returns a repository over d.
func NewRepository(d *db.DB) *Repository {
	return &Repository{db: d}
}

// q runs queries in the transaction ctx carries, or else on the pool: inside
// db.Tx a query must never take a second connection (docs/architecture.md §5).
func (r *Repository) q(ctx context.Context) *Queries {
	return New(r.db.Conn(ctx))
}

// ListTenantIDs implements identity.Repository.
func (r *Repository) ListTenantIDs(ctx context.Context, limit int32) ([]uuid.UUID, error) {
	tenants, err := r.q(ctx).ListTenants(ctx, limit)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(tenants))
	for i, t := range tenants {
		ids[i] = t.ID
	}
	return ids, nil
}

// ListStaffRoles implements identity.Repository.
func (r *Repository) ListStaffRoles(ctx context.Context, tenantID, authUserID uuid.UUID) ([]identity.Role, error) {
	rows, err := r.q(ctx).ListStaffRoles(ctx, ListStaffRolesParams{TenantID: tenantID, AuthUserID: authUserID})
	if err != nil {
		return nil, err
	}
	roles := make([]identity.Role, len(rows))
	for i, role := range rows {
		roles[i] = identity.Role(role)
	}
	return roles, nil
}

// FindCustomerID implements identity.Repository.
func (r *Repository) FindCustomerID(ctx context.Context, tenantID, authUserID uuid.UUID) (uuid.UUID, error) {
	c, err := r.q(ctx).GetCustomerByAuthUser(ctx, GetCustomerByAuthUserParams{TenantID: tenantID, AuthUserID: authUserID})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.UUID{}, identity.ErrNotFound
	}
	if err != nil {
		return uuid.UUID{}, err
	}
	return c.ID, nil
}

// UpsertCustomer implements identity.Repository.
func (r *Repository) UpsertCustomer(ctx context.Context, tenantID, authUserID uuid.UUID, c identity.Customer, at time.Time) (identity.Customer, error) {
	var email *string
	if c.Email != "" {
		email = &c.Email
	}
	row, err := r.q(ctx).UpsertCustomer(ctx, UpsertCustomerParams{
		TenantID: tenantID, AuthUserID: &authUserID, Name: c.Name, Email: email, Phone: &c.Phone, CreatedAt: at,
	})
	if err != nil {
		return identity.Customer{}, err
	}
	out := identity.Customer{ID: row.ID, Name: row.Name}
	if row.Email != nil {
		out.Email = *row.Email
	}
	if row.Phone != nil {
		out.Phone = *row.Phone
	}
	return out, nil
}
