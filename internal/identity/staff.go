package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/audit"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
)

// InviteTTL is how long an invite link can be used (§8).
const InviteTTL = 7 * 24 * time.Hour

// StaffMember is someone with a staff role in a tenant.
type StaffMember struct {
	AuthUserID uuid.UUID
	// Email is the lowercase email they joined with; empty for staff added
	// by SQL before invites existed (README).
	Email string
	// Roles are sorted. Staff added through the CMS have exactly one.
	Roles []Role
	Since time.Time
}

// HasRole reports whether the member holds role.
func (m StaffMember) HasRole(role Role) bool {
	return slices.Contains(m.Roles, role)
}

// StaffInvite is a link the owner sends to someone to make them staff.
type StaffInvite struct {
	ID        uuid.UUID
	Email     string // lowercase; only a user signed in with it can accept
	Role      Role
	InvitedBy uuid.UUID
	CreatedAt time.Time
	ExpiresAt time.Time
	// AcceptedAt and RevokedAt stay zero while the invite is open.
	AcceptedAt time.Time
	RevokedAt  time.Time
}

// usableAt reports whether the invite can still be accepted at now.
func (i StaffInvite) usableAt(now time.Time) bool {
	return i.AcceptedAt.IsZero() && i.RevokedAt.IsZero() && now.Before(i.ExpiresAt)
}

// Staff is what the owner sees on the staff screen (C8).
type Staff struct {
	Members []StaffMember // oldest first
	Invites []StaffInvite // open and not expired, oldest first
}

// StaffInviteInput is what the owner types to invite someone.
type StaffInviteInput struct {
	Email string
	Role  Role
}

// IssuedInvite is a new invite and the secret of its link. The token is
// returned once; only its hash is stored.
type IssuedInvite struct {
	Invite StaffInvite
	Token  string
}

// Reasons an invite cannot be accepted, and the last-owner guard (§8).
var (
	ErrEmailRequired = &apperr.PreconditionError{
		Reason:  "email_required",
		Message: "Masuk dengan email dan kata sandi untuk menerima undangan staf.",
	}
	ErrInviteInvalid = &apperr.PreconditionError{
		Reason:  "invite_invalid",
		Message: "Undangan ini sudah tidak berlaku. Minta undangan baru ke pemilik toko.",
	}
	ErrInviteOtherEmail = &apperr.PreconditionError{
		Reason:  "invite_other_email",
		Message: "Undangan ini untuk email lain. Masuk dengan email yang diundang.",
	}
	ErrAlreadyStaff = &apperr.PreconditionError{
		Reason:  "already_staff",
		Message: "Akun ini sudah menjadi staf toko.",
	}
	ErrLastOwner = &apperr.PreconditionError{
		Reason:  "last_owner",
		Message: "Toko harus punya minimal satu owner. Jadikan staf lain owner dulu.",
	}
)

// Audit reasons: staff changes have no reason field in the CMS, so each
// action records what happened.
const (
	reasonInvited       = "Owner mengundang staf"
	reasonInviteRevoked = "Owner membatalkan undangan staf"
	reasonJoined        = "Staf menerima undangan"
	reasonRoleChanged   = "Owner mengubah peran staf"
	reasonRemoved       = "Owner mencabut akses staf"
	reasonInviterLeft   = "Pengundang bukan owner lagi"
)

// Transactor runs a unit of work in one transaction; *db.DB implements it.
type Transactor interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
}

// StaffDeps are what StaffService works with.
type StaffDeps struct {
	Repo     StaffRepository
	Identity *Service
	Tx       Transactor
	Clock    clock.Clock
}

// StaffService manages the shop's staff (§8, C8): the owner invites people,
// changes their role, and removes them; an invited person accepts. Every
// change runs in one transaction under the tenant's staff lock and is
// audited.
type StaffService struct {
	repo     StaffRepository
	identity *Service
	tx       Transactor
	clock    clock.Clock
}

// NewStaffService returns a StaffService over d.
func NewStaffService(d StaffDeps) *StaffService {
	return &StaffService{repo: d.Repo, identity: d.Identity, tx: d.Tx, clock: d.Clock}
}

// List returns the staff and the invites that can still be used.
func (s *StaffService) List(ctx context.Context) (Staff, error) {
	p, err := Authorize(ctx, s.identity, ModuleStaff, ActionRead)
	if err != nil {
		return Staff{}, err
	}
	members, err := s.repo.ListStaffMembers(ctx, p.TenantID)
	if err != nil {
		return Staff{}, fmt.Errorf("list staff: %w", err)
	}
	invites, err := s.repo.ListOpenStaffInvites(ctx, p.TenantID, s.clock.Now())
	if err != nil {
		return Staff{}, fmt.Errorf("list staff invites: %w", err)
	}
	return Staff{Members: members, Invites: invites}, nil
}

// Invite creates an invite for in.Email with in.Role, replacing the email's
// open invite if it has one.
func (s *StaffService) Invite(ctx context.Context, in StaffInviteInput) (IssuedInvite, error) {
	p, err := Authorize(ctx, s.identity, ModuleStaff, ActionInvite)
	if err != nil {
		return IssuedInvite{}, err
	}
	email := normalizeEmail(in.Email)
	f := apperr.Fields{}
	f.Check(email != "", "email", "Email wajib diisi.")
	f.Check(email == "" || (validEmail(email) && ascii(email)), "email", "Email tidak valid, misalnya nama@contoh.com.")
	f.Check(in.Role.valid(), "role", "Pilih peran: owner atau kitchen.")
	if err := f.Err(); err != nil {
		return IssuedInvite{}, err
	}

	token := rand.Text()
	now := s.clock.Now()
	var out IssuedInvite
	err = s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.lockFor(ctx, p, ActionInvite); err != nil {
			return err
		}
		taken, err := s.repo.StaffEmailTaken(ctx, p.TenantID, email)
		if err != nil {
			return err
		}
		if taken {
			return &apperr.ValidationError{Fields: map[string]string{"email": "Email ini sudah menjadi staf."}, Conflict: true}
		}
		replaced, err := s.repo.RevokeOpenStaffInvites(ctx, p.TenantID, email, now)
		if err != nil {
			return err
		}
		inv, err := s.repo.CreateStaffInvite(ctx, p.TenantID, StaffInvite{
			Email: email, Role: in.Role, InvitedBy: p.AuthUserID, CreatedAt: now, ExpiresAt: now.Add(InviteTTL),
		}, HashInviteToken(token))
		if err != nil {
			return err
		}
		var before any
		if len(replaced) > 0 {
			ids := make([]uuid.UUID, len(replaced))
			for i, r := range replaced {
				ids[i] = r.ID
			}
			before = map[string]any{"replaced_invites": ids}
		}
		if err := s.repo.Audit(ctx, audit.Entry{
			TenantID: p.TenantID, ActorID: p.AuthUserID, Action: "identity.staff.invited",
			Entity: "staff_invite", EntityID: inv.ID, Before: before,
			After:  map[string]any{"email": inv.Email, "role": inv.Role, "expires_at": inv.ExpiresAt},
			Reason: reasonInvited, At: now,
		}); err != nil {
			return err
		}
		out = IssuedInvite{Invite: inv, Token: token}
		return nil
	})
	if err != nil {
		return IssuedInvite{}, fmt.Errorf("invite staff: %w", err)
	}
	return out, nil
}

// RevokeInvite cancels an open invite.
func (s *StaffService) RevokeInvite(ctx context.Context, id uuid.UUID) error {
	p, err := Authorize(ctx, s.identity, ModuleStaff, ActionInvite)
	if err != nil {
		return err
	}
	if id == uuid.Nil {
		return &apperr.ValidationError{Fields: map[string]string{"invite_id": "Pilih undangannya."}}
	}
	now := s.clock.Now()
	err = s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.lockFor(ctx, p, ActionInvite); err != nil {
			return err
		}
		inv, err := s.repo.RevokeStaffInvite(ctx, p.TenantID, id, now)
		if err != nil {
			return err
		}
		return s.repo.Audit(ctx, audit.Entry{
			TenantID: p.TenantID, ActorID: p.AuthUserID, Action: "identity.staff.invite_revoked",
			Entity: "staff_invite", EntityID: inv.ID,
			Before: map[string]any{"email": inv.Email, "role": inv.Role},
			Reason: reasonInviteRevoked, At: now,
		})
	})
	if err != nil {
		return fmt.Errorf("revoke staff invite %s: %w", id, err)
	}
	return nil
}

// Accept makes the caller staff with the role of the invite whose link
// carries token. The caller must be signed in with the invited email.
func (s *StaffService) Accept(ctx context.Context, token string) (StaffMember, error) {
	user, ok := AuthUserFrom(ctx)
	if !ok {
		return StaffMember{}, ErrUnauthenticated
	}
	email := normalizeEmail(user.Email)
	if email == "" {
		return StaffMember{}, ErrEmailRequired
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return StaffMember{}, ErrInviteInvalid
	}
	tenantID := s.identity.tenants.TenantID(ctx)
	hash := HashInviteToken(token)
	now := s.clock.Now()

	// Any signed-in user may call this, so a token that matches nothing is
	// refused before taking the staff lock: guesses cannot hold up the
	// owner's changes. A match is read again under the lock.
	switch _, err := s.repo.FindStaffInviteByToken(ctx, tenantID, hash); {
	case errors.Is(err, ErrNotFound):
		return StaffMember{}, ErrInviteInvalid
	case err != nil:
		return StaffMember{}, fmt.Errorf("accept staff invite: %w", err)
	}

	var out StaffMember
	err := s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.repo.LockStaff(ctx, tenantID); err != nil {
			return err
		}
		inv, err := s.repo.FindStaffInviteByToken(ctx, tenantID, hash)
		if errors.Is(err, ErrNotFound) {
			return ErrInviteInvalid
		}
		if err != nil {
			return err
		}
		if !inv.usableAt(now) {
			return ErrInviteInvalid
		}
		if inv.Email != email {
			return ErrInviteOtherEmail
		}
		switch _, err := s.repo.GetStaffMember(ctx, tenantID, user.ID); {
		case err == nil:
			return ErrAlreadyStaff
		case !errors.Is(err, ErrNotFound):
			return err
		}
		if err := s.repo.AddStaffMember(ctx, tenantID, user.ID, email, inv.Role, now); err != nil {
			return err
		}
		if err := s.repo.MarkStaffInviteAccepted(ctx, tenantID, inv.ID, user.ID, now); err != nil {
			return err
		}
		if err := s.repo.Audit(ctx, audit.Entry{
			TenantID: tenantID, ActorID: user.ID, Action: "identity.staff.joined",
			Entity: "staff_member", EntityID: user.ID,
			After:  map[string]any{"email": email, "roles": []Role{inv.Role}, "invite_id": inv.ID},
			Reason: reasonJoined, At: now,
		}); err != nil {
			return err
		}
		out = StaffMember{AuthUserID: user.ID, Email: email, Roles: []Role{inv.Role}, Since: now}
		return nil
	})
	if err != nil {
		return StaffMember{}, fmt.Errorf("accept staff invite: %w", err)
	}
	return out, nil
}

// SetRole gives a staff member exactly role. The last owner keeps the owner
// role.
func (s *StaffService) SetRole(ctx context.Context, userID uuid.UUID, role Role) (StaffMember, error) {
	p, err := Authorize(ctx, s.identity, ModuleStaff, ActionUpdate)
	if err != nil {
		return StaffMember{}, err
	}
	f := apperr.Fields{}
	f.Check(userID != uuid.Nil, "auth_user_id", "Pilih stafnya.")
	f.Check(role.valid(), "role", "Pilih peran: owner atau kitchen.")
	if err := f.Err(); err != nil {
		return StaffMember{}, err
	}
	now := s.clock.Now()
	var out StaffMember
	err = s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.lockFor(ctx, p, ActionUpdate); err != nil {
			return err
		}
		m, err := s.repo.GetStaffMember(ctx, p.TenantID, userID)
		if err != nil {
			return err
		}
		if slices.Equal(m.Roles, []Role{role}) {
			out = m
			return nil
		}
		if m.HasRole(RoleOwner) && role != RoleOwner {
			if err := s.keepAnOwner(ctx, p.TenantID, userID); err != nil {
				return err
			}
		}
		if !Can(Principal{Roles: []Role{role}}, ModuleStaff, ActionInvite) {
			if err := s.revokeInvitesBy(ctx, p, userID, now); err != nil {
				return err
			}
		}
		if err := s.repo.ReplaceStaffRoles(ctx, p.TenantID, userID, role, now); err != nil {
			return err
		}
		if err := s.repo.Audit(ctx, audit.Entry{
			TenantID: p.TenantID, ActorID: p.AuthUserID, Action: "identity.staff.role_changed",
			Entity: "staff_member", EntityID: userID,
			Before: map[string]any{"email": m.Email, "roles": m.Roles},
			After:  map[string]any{"email": m.Email, "roles": []Role{role}},
			Reason: reasonRoleChanged, At: now,
		}); err != nil {
			return err
		}
		m.Roles = []Role{role}
		out = m
		return nil
	})
	if err != nil {
		return StaffMember{}, fmt.Errorf("set role of staff %s: %w", userID, err)
	}
	return out, nil
}

// Remove takes every role from a staff member. The last owner stays.
func (s *StaffService) Remove(ctx context.Context, userID uuid.UUID) error {
	p, err := Authorize(ctx, s.identity, ModuleStaff, ActionDelete)
	if err != nil {
		return err
	}
	if userID == uuid.Nil {
		return &apperr.ValidationError{Fields: map[string]string{"auth_user_id": "Pilih stafnya."}}
	}
	now := s.clock.Now()
	err = s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.lockFor(ctx, p, ActionDelete); err != nil {
			return err
		}
		m, err := s.repo.GetStaffMember(ctx, p.TenantID, userID)
		if err != nil {
			return err
		}
		if m.HasRole(RoleOwner) {
			if err := s.keepAnOwner(ctx, p.TenantID, userID); err != nil {
				return err
			}
		}
		if err := s.revokeInvitesBy(ctx, p, userID, now); err != nil {
			return err
		}
		if err := s.repo.RemoveStaffMember(ctx, p.TenantID, userID); err != nil {
			return err
		}
		return s.repo.Audit(ctx, audit.Entry{
			TenantID: p.TenantID, ActorID: p.AuthUserID, Action: "identity.staff.removed",
			Entity: "staff_member", EntityID: userID,
			Before: map[string]any{"email": m.Email, "roles": m.Roles},
			Reason: reasonRemoved, At: now,
		})
	})
	if err != nil {
		return fmt.Errorf("remove staff %s: %w", userID, err)
	}
	return nil
}

// lockFor takes the staff lock and checks again that the caller may do
// action. Principal was read before the lock, so another owner may have
// removed them meanwhile, and a removed owner must not change staff.
func (s *StaffService) lockFor(ctx context.Context, p Principal, action Action) error {
	if err := s.repo.LockStaff(ctx, p.TenantID); err != nil {
		return err
	}
	m, err := s.repo.GetStaffMember(ctx, p.TenantID, p.AuthUserID)
	switch {
	case errors.Is(err, ErrNotFound):
		return forbidden(ModuleStaff, action)
	case err != nil:
		return err
	}
	p.Roles = m.Roles
	if !Can(p, ModuleStaff, action) {
		return forbidden(ModuleStaff, action)
	}
	return nil
}

// revokeInvitesBy revokes the open invites userID made, because they may no
// longer invite staff: an owner removed or demoted must not get back in
// through a link they sent themselves. Each revoked invite is audited with
// the actor who took the role.
func (s *StaffService) revokeInvitesBy(ctx context.Context, p Principal, userID uuid.UUID, now time.Time) error {
	revoked, err := s.repo.RevokeStaffInvitesBy(ctx, p.TenantID, userID, now)
	if err != nil {
		return err
	}
	for _, inv := range revoked {
		if err := s.repo.Audit(ctx, audit.Entry{
			TenantID: p.TenantID, ActorID: p.AuthUserID, Action: "identity.staff.invite_revoked",
			Entity: "staff_invite", EntityID: inv.ID,
			Before: map[string]any{"email": inv.Email, "role": inv.Role, "invited_by": inv.InvitedBy},
			Reason: reasonInviterLeft, At: now,
		}); err != nil {
			return err
		}
	}
	return nil
}

// keepAnOwner refuses a change that takes the owner role from userID when
// no other owner would be left. It runs under the staff lock.
func (s *StaffService) keepAnOwner(ctx context.Context, tenantID, userID uuid.UUID) error {
	others, err := s.repo.CountOtherOwners(ctx, tenantID, userID)
	if err != nil {
		return err
	}
	if others == 0 {
		return ErrLastOwner
	}
	return nil
}

// HashInviteToken is what staff_invites stores of a token: its SHA-256.
func HashInviteToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// normalizeEmail trims and lowercases an email, as Supabase stores it.
func normalizeEmail(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// ascii reports whether s has only ASCII characters. Staff emails are
// limited to ASCII so that Go's strings.ToLower and Postgres lower(), which
// guards the column, agree whatever the database's collation.
func ascii(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// valid reports whether r is a role staff can hold.
func (r Role) valid() bool {
	return slices.Contains(Roles, r)
}
