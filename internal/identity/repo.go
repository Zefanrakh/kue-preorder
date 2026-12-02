package identity

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/platform/audit"
)

// Repository is the persistence port of the identity module.
type Repository interface {
	// ListTenantIDs returns up to limit tenant ids, oldest first.
	ListTenantIDs(ctx context.Context, limit int32) ([]uuid.UUID, error)
	// ListStaffRoles returns the user's roles in the tenant, sorted.
	ListStaffRoles(ctx context.Context, tenantID, authUserID uuid.UUID) ([]Role, error)
	// FindCustomerID returns ErrNotFound when the user has no customer
	// record in the tenant.
	FindCustomerID(ctx context.Context, tenantID, authUserID uuid.UUID) (uuid.UUID, error)
	// UpsertCustomer creates the user's customer record in the tenant, or
	// updates its name, email, and phone, and returns it.
	UpsertCustomer(ctx context.Context, tenantID, authUserID uuid.UUID, c Customer, at time.Time) (Customer, error)
}

// StaffRepository is the persistence port of staff management. Its methods
// join the transaction in ctx (platform/db.Tx). AddStaffMember and
// ReplaceStaffRoles run two statements each, so call them inside a Tx: alone,
// a failure between the two leaves a member without the role.
type StaffRepository interface {
	// LockStaff serializes staff changes in the tenant until the
	// transaction ends.
	LockStaff(ctx context.Context, tenantID uuid.UUID) error
	// ListStaffMembers returns the tenant's staff, oldest first.
	ListStaffMembers(ctx context.Context, tenantID uuid.UUID) ([]StaffMember, error)
	// GetStaffMember returns ErrNotFound when the user is not staff.
	GetStaffMember(ctx context.Context, tenantID, authUserID uuid.UUID) (StaffMember, error)
	// StaffEmailTaken reports whether a staff member joined with email.
	StaffEmailTaken(ctx context.Context, tenantID uuid.UUID, email string) (bool, error)
	// CountOtherOwners counts the owners other than authUserID.
	CountOtherOwners(ctx context.Context, tenantID, authUserID uuid.UUID) (int, error)
	// AddStaffMember makes the user staff with role.
	AddStaffMember(ctx context.Context, tenantID, authUserID uuid.UUID, email string, role Role, at time.Time) error
	// ReplaceStaffRoles leaves the member with role only.
	ReplaceStaffRoles(ctx context.Context, tenantID, authUserID uuid.UUID, role Role, at time.Time) error
	// RemoveStaffMember removes the member and their roles.
	RemoveStaffMember(ctx context.Context, tenantID, authUserID uuid.UUID) error

	// ListOpenStaffInvites returns the invites not used, revoked, or expired
	// at now, oldest first.
	ListOpenStaffInvites(ctx context.Context, tenantID uuid.UUID, now time.Time) ([]StaffInvite, error)
	// CreateStaffInvite stores inv with the hash of its token.
	CreateStaffInvite(ctx context.Context, tenantID uuid.UUID, inv StaffInvite, tokenHash []byte) (StaffInvite, error)
	// RevokeOpenStaffInvites revokes the email's open invites and returns them.
	RevokeOpenStaffInvites(ctx context.Context, tenantID uuid.UUID, email string, at time.Time) ([]StaffInvite, error)
	// RevokeStaffInvitesBy revokes the open invites made by invitedBy and
	// returns them.
	RevokeStaffInvitesBy(ctx context.Context, tenantID, invitedBy uuid.UUID, at time.Time) ([]StaffInvite, error)
	// RevokeStaffInvite revokes an open invite; ErrNotFound when there is
	// no open invite with that id.
	RevokeStaffInvite(ctx context.Context, tenantID, id uuid.UUID, at time.Time) (StaffInvite, error)
	// FindStaffInviteByToken returns the invite with the token hash, open or
	// not; ErrNotFound when there is none.
	FindStaffInviteByToken(ctx context.Context, tenantID uuid.UUID, tokenHash []byte) (StaffInvite, error)
	// MarkStaffInviteAccepted records that the user accepted the open invite.
	MarkStaffInviteAccepted(ctx context.Context, tenantID, id, authUserID uuid.UUID, at time.Time) error

	// Audit writes a staff change's audit entry.
	Audit(ctx context.Context, e audit.Entry) error
}
