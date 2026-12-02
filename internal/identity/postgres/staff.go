package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/platform/audit"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db"
)

// StaffRepository implements identity.StaffRepository. Every query runs
// through db.Conn, so it joins the caller's transaction (platform/db.Tx).
type StaffRepository struct {
	db *db.DB
}

var _ identity.StaffRepository = (*StaffRepository)(nil)

// NewStaffRepository returns a staff repository over d.
func NewStaffRepository(d *db.DB) *StaffRepository {
	return &StaffRepository{db: d}
}

func (r *StaffRepository) q(ctx context.Context) *Queries {
	return New(r.db.Conn(ctx))
}

// LockStaff implements identity.StaffRepository.
func (r *StaffRepository) LockStaff(ctx context.Context, tenantID uuid.UUID) error {
	return r.q(ctx).LockStaff(ctx, tenantID.String())
}

// ListStaffMembers implements identity.StaffRepository.
func (r *StaffRepository) ListStaffMembers(ctx context.Context, tenantID uuid.UUID) ([]identity.StaffMember, error) {
	rows, err := r.q(ctx).ListStaffMembers(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]identity.StaffMember, len(rows))
	for i, row := range rows {
		out[i] = staffMember(row.AuthUserID, row.Email, row.CreatedAt, row.Roles)
	}
	return out, nil
}

// GetStaffMember implements identity.StaffRepository.
func (r *StaffRepository) GetStaffMember(ctx context.Context, tenantID, authUserID uuid.UUID) (identity.StaffMember, error) {
	row, err := r.q(ctx).GetStaffMember(ctx, GetStaffMemberParams{TenantID: tenantID, AuthUserID: authUserID})
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.StaffMember{}, identity.ErrNotFound
	}
	if err != nil {
		return identity.StaffMember{}, err
	}
	return staffMember(row.AuthUserID, row.Email, row.CreatedAt, row.Roles), nil
}

func staffMember(id uuid.UUID, email string, since time.Time, roles []string) identity.StaffMember {
	m := identity.StaffMember{AuthUserID: id, Email: email, Since: since, Roles: make([]identity.Role, len(roles))}
	for i, role := range roles {
		m.Roles[i] = identity.Role(role)
	}
	return m
}

// StaffEmailTaken implements identity.StaffRepository.
func (r *StaffRepository) StaffEmailTaken(ctx context.Context, tenantID uuid.UUID, email string) (bool, error) {
	return r.q(ctx).StaffEmailTaken(ctx, StaffEmailTakenParams{TenantID: tenantID, Email: email})
}

// CountOtherOwners implements identity.StaffRepository.
func (r *StaffRepository) CountOtherOwners(ctx context.Context, tenantID, authUserID uuid.UUID) (int, error) {
	n, err := r.q(ctx).CountOtherOwners(ctx, CountOtherOwnersParams{TenantID: tenantID, AuthUserID: authUserID})
	return int(n), err
}

// AddStaffMember implements identity.StaffRepository.
func (r *StaffRepository) AddStaffMember(ctx context.Context, tenantID, authUserID uuid.UUID, email string, role identity.Role, at time.Time) error {
	q := r.q(ctx)
	if err := q.AddStaffMember(ctx, AddStaffMemberParams{TenantID: tenantID, AuthUserID: authUserID, Email: email, CreatedAt: at}); err != nil {
		return err
	}
	return q.GrantStaffRole(ctx, GrantStaffRoleParams{TenantID: tenantID, AuthUserID: authUserID, Role: string(role), CreatedAt: at})
}

// ReplaceStaffRoles implements identity.StaffRepository.
func (r *StaffRepository) ReplaceStaffRoles(ctx context.Context, tenantID, authUserID uuid.UUID, role identity.Role, at time.Time) error {
	q := r.q(ctx)
	if err := q.ClearStaffRoles(ctx, ClearStaffRolesParams{TenantID: tenantID, AuthUserID: authUserID}); err != nil {
		return err
	}
	return q.GrantStaffRole(ctx, GrantStaffRoleParams{TenantID: tenantID, AuthUserID: authUserID, Role: string(role), CreatedAt: at})
}

// RemoveStaffMember implements identity.StaffRepository.
func (r *StaffRepository) RemoveStaffMember(ctx context.Context, tenantID, authUserID uuid.UUID) error {
	n, err := r.q(ctx).RemoveStaffMember(ctx, RemoveStaffMemberParams{TenantID: tenantID, AuthUserID: authUserID})
	if err != nil {
		return err
	}
	if n == 0 {
		return identity.ErrNotFound
	}
	return nil
}

// ListOpenStaffInvites implements identity.StaffRepository.
func (r *StaffRepository) ListOpenStaffInvites(ctx context.Context, tenantID uuid.UUID, now time.Time) ([]identity.StaffInvite, error) {
	rows, err := r.q(ctx).ListOpenStaffInvites(ctx, ListOpenStaffInvitesParams{TenantID: tenantID, Now: now})
	if err != nil {
		return nil, err
	}
	return staffInvites(rows), nil
}

// CreateStaffInvite implements identity.StaffRepository.
func (r *StaffRepository) CreateStaffInvite(ctx context.Context, tenantID uuid.UUID, inv identity.StaffInvite, tokenHash []byte) (identity.StaffInvite, error) {
	row, err := r.q(ctx).CreateStaffInvite(ctx, CreateStaffInviteParams{
		TenantID: tenantID, Email: inv.Email, Role: string(inv.Role), TokenHash: tokenHash,
		InvitedBy: inv.InvitedBy, CreatedAt: inv.CreatedAt, ExpiresAt: inv.ExpiresAt,
	})
	if err != nil {
		return identity.StaffInvite{}, err
	}
	return staffInvite(row), nil
}

// RevokeOpenStaffInvites implements identity.StaffRepository.
func (r *StaffRepository) RevokeOpenStaffInvites(ctx context.Context, tenantID uuid.UUID, email string, at time.Time) ([]identity.StaffInvite, error) {
	rows, err := r.q(ctx).RevokeOpenStaffInvites(ctx, RevokeOpenStaffInvitesParams{TenantID: tenantID, Email: email, RevokedAt: &at})
	if err != nil {
		return nil, err
	}
	return staffInvites(rows), nil
}

// RevokeStaffInvitesBy implements identity.StaffRepository.
func (r *StaffRepository) RevokeStaffInvitesBy(ctx context.Context, tenantID, invitedBy uuid.UUID, at time.Time) ([]identity.StaffInvite, error) {
	rows, err := r.q(ctx).RevokeStaffInvitesBy(ctx, RevokeStaffInvitesByParams{TenantID: tenantID, InvitedBy: invitedBy, RevokedAt: &at})
	if err != nil {
		return nil, err
	}
	return staffInvites(rows), nil
}

// RevokeStaffInvite implements identity.StaffRepository.
func (r *StaffRepository) RevokeStaffInvite(ctx context.Context, tenantID, id uuid.UUID, at time.Time) (identity.StaffInvite, error) {
	row, err := r.q(ctx).RevokeStaffInvite(ctx, RevokeStaffInviteParams{TenantID: tenantID, ID: id, RevokedAt: &at})
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.StaffInvite{}, identity.ErrNotFound
	}
	if err != nil {
		return identity.StaffInvite{}, err
	}
	return staffInvite(row), nil
}

// FindStaffInviteByToken implements identity.StaffRepository.
func (r *StaffRepository) FindStaffInviteByToken(ctx context.Context, tenantID uuid.UUID, tokenHash []byte) (identity.StaffInvite, error) {
	row, err := r.q(ctx).GetStaffInviteByToken(ctx, GetStaffInviteByTokenParams{TenantID: tenantID, TokenHash: tokenHash})
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.StaffInvite{}, identity.ErrNotFound
	}
	if err != nil {
		return identity.StaffInvite{}, err
	}
	return staffInvite(row), nil
}

// MarkStaffInviteAccepted implements identity.StaffRepository.
func (r *StaffRepository) MarkStaffInviteAccepted(ctx context.Context, tenantID, id, authUserID uuid.UUID, at time.Time) error {
	n, err := r.q(ctx).MarkStaffInviteAccepted(ctx, MarkStaffInviteAcceptedParams{
		TenantID: tenantID, ID: id, AcceptedBy: &authUserID, AcceptedAt: &at,
	})
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("staff invite %s is no longer open", id)
	}
	return nil
}

// Audit implements identity.StaffRepository.
func (r *StaffRepository) Audit(ctx context.Context, e audit.Entry) error {
	return audit.Record(ctx, r.db.Conn(ctx), e)
}

func staffInvites(rows []StaffInvite) []identity.StaffInvite {
	out := make([]identity.StaffInvite, len(rows))
	for i, row := range rows {
		out[i] = staffInvite(row)
	}
	return out
}

func staffInvite(row StaffInvite) identity.StaffInvite {
	inv := identity.StaffInvite{
		ID: row.ID, Email: row.Email, Role: identity.Role(row.Role), InvitedBy: row.InvitedBy,
		CreatedAt: row.CreatedAt, ExpiresAt: row.ExpiresAt,
	}
	if row.AcceptedAt != nil {
		inv.AcceptedAt = *row.AcceptedAt
	}
	if row.RevokedAt != nil {
		inv.RevokedAt = *row.RevokedAt
	}
	return inv
}
