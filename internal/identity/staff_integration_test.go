//go:build integration

package identity_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/identity/postgres"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

var staffNow = time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)

type tenantOf uuid.UUID

func (t tenantOf) TenantID(context.Context) uuid.UUID { return uuid.UUID(t) }

// staffEnv is the staff service of one tenant over a test database.
type staffEnv struct {
	t      *testing.T
	d      *db.DB
	clk    *clock.Fake
	tenant uuid.UUID
	ids    *identity.Service
	svc    *identity.StaffService
}

func newStaffEnv(t *testing.T, d *db.DB, tenant uuid.UUID) *staffEnv {
	t.Helper()
	clk := clock.NewFake(staffNow)
	ids := identity.NewService(postgres.NewRepository(d), tenantOf(tenant))
	return &staffEnv{
		t: t, d: d, clk: clk, tenant: tenant, ids: ids,
		svc: identity.NewStaffService(identity.StaffDeps{Repo: postgres.NewStaffRepository(d), Identity: ids, Tx: d, Clock: clk}),
	}
}

// as signs ctx in as user with email ("" for a WhatsApp sign-in).
func as(ctx context.Context, user uuid.UUID, email string) context.Context {
	return identity.WithAuthUser(ctx, identity.AuthUser{ID: user, Email: email, MFA: true})
}

// addStaff makes a staff member directly, as the README's SQL does.
func (e *staffEnv) addStaff(email string, role identity.Role) uuid.UUID {
	e.t.Helper()
	user := uuid.New()
	if err := postgres.NewStaffRepository(e.d).AddStaffMember(e.t.Context(), e.tenant, user, email, role, staffNow); err != nil {
		e.t.Fatalf("AddStaffMember() error = %v", err)
	}
	return user
}

func (e *staffEnv) invite(ctx context.Context, email string, role identity.Role) identity.IssuedInvite {
	e.t.Helper()
	issued, err := e.svc.Invite(ctx, identity.StaffInviteInput{Email: email, Role: role})
	noErr(e.t, err)
	return issued
}

func (e *staffEnv) roles(user uuid.UUID) []identity.Role {
	e.t.Helper()
	p, err := e.ids.Principal(as(e.t.Context(), user, ""))
	noErr(e.t, err)
	return p.Roles
}

// audited returns the actions recorded in the tenant's audit log by actor.
func (e *staffEnv) audited(actor uuid.UUID) []string {
	e.t.Helper()
	rows, err := e.d.Pool().Query(e.t.Context(),
		"select action from audit_log where tenant_id = $1 and actor_id = $2 order by created_at, action", e.tenant, actor)
	noErr(e.t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		noErr(e.t, rows.Scan(&a))
		out = append(out, a)
	}
	noErr(e.t, rows.Err())
	return out
}

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func reason(err error) string {
	var p *apperr.PreconditionError
	if errors.As(err, &p) {
		return p.Reason
	}
	return ""
}

func fieldErrors(err error) (map[string]string, bool) {
	var v *apperr.ValidationError
	if errors.As(err, &v) {
		return v.Fields, v.Conflict
	}
	return nil, false
}

// The owner invites ibu by email; ibu signs in with that email, opens the
// link, and is kitchen staff from her next request.
func TestStaff_InviteAndAccept(t *testing.T) {
	e := newStaffEnv(t, dbtest.New(t), dbtest.DefaultTenantID)
	boss := e.addStaff("", identity.RoleOwner)
	ctx := as(t.Context(), boss, "boss@contoh.com")

	issued := e.invite(ctx, "  Ibu@Contoh.COM ", identity.RoleKitchen)
	inv := issued.Invite
	if inv.Email != "ibu@contoh.com" || inv.Role != identity.RoleKitchen || inv.InvitedBy != boss ||
		!inv.CreatedAt.Equal(staffNow) || !inv.ExpiresAt.Equal(staffNow.Add(7*24*time.Hour)) || len(issued.Token) < 26 {
		t.Errorf("Invite() = %+v, token %q; want ibu@contoh.com as kitchen until %s", inv, issued.Token, staffNow.Add(7*24*time.Hour))
	}
	var stored []byte
	noErr(t, e.d.Pool().QueryRow(t.Context(), "select token_hash from staff_invites where id = $1", inv.ID).Scan(&stored))
	if sum := sha256.Sum256([]byte(issued.Token)); !slices.Equal(stored, sum[:]) {
		t.Errorf("stored token_hash = %x, want the SHA-256 of the token, never the token", stored)
	}
	staff, err := e.svc.List(ctx)
	noErr(t, err)
	if len(staff.Members) != 1 || staff.Members[0].AuthUserID != boss || len(staff.Invites) != 1 || staff.Invites[0].ID != inv.ID {
		t.Errorf("List() before accepting = %+v, want the owner and the open invite", staff)
	}

	ibu := uuid.New()
	joined := staffNow.Add(time.Minute)
	e.clk.Set(joined)
	m, err := e.svc.Accept(as(t.Context(), ibu, "ibu@contoh.com"), issued.Token)
	noErr(t, err)
	want := identity.StaffMember{AuthUserID: ibu, Email: "ibu@contoh.com", Roles: []identity.Role{identity.RoleKitchen}, Since: joined}
	if m.AuthUserID != want.AuthUserID || m.Email != want.Email || !slices.Equal(m.Roles, want.Roles) || !m.Since.Equal(joined) {
		t.Errorf("Accept() = %+v, want %+v", m, want)
	}
	if got := e.roles(ibu); !slices.Equal(got, []identity.Role{identity.RoleKitchen}) {
		t.Errorf("ibu's roles = %v, want [kitchen]", got)
	}
	var acceptedBy uuid.UUID
	var acceptedAt time.Time
	noErr(t, e.d.Pool().QueryRow(t.Context(), "select accepted_by, accepted_at from staff_invites where id = $1", inv.ID).Scan(&acceptedBy, &acceptedAt))
	if acceptedBy != ibu || !acceptedAt.Equal(joined) {
		t.Errorf("invite accepted by %s at %s, want ibu at %s", acceptedBy, acceptedAt, joined)
	}
	staff, err = e.svc.List(ctx)
	noErr(t, err)
	if len(staff.Members) != 2 || staff.Members[1].AuthUserID != ibu || staff.Members[1].Email != "ibu@contoh.com" ||
		!staff.Members[1].Since.Equal(joined) || len(staff.Invites) != 0 {
		t.Errorf("List() after accepting = %+v, want the owner then ibu, no invites", staff)
	}

	// A link works once.
	if _, err := e.svc.Accept(as(t.Context(), ibu, "ibu@contoh.com"), issued.Token); reason(err) != "invite_invalid" {
		t.Errorf("accepting again: error = %v, want invite_invalid", err)
	}
	if got := e.audited(boss); !slices.Equal(got, []string{"identity.staff.invited"}) {
		t.Errorf("owner's audit = %v, want the invite", got)
	}
	if got := e.audited(ibu); !slices.Equal(got, []string{"identity.staff.joined"}) {
		t.Errorf("ibu's audit = %v, want joining", got)
	}
}

// Every refusal leaves the invite usable for the right person.
func TestStaff_AcceptRefusals(t *testing.T) {
	e := newStaffEnv(t, dbtest.New(t), dbtest.DefaultTenantID)
	boss := e.addStaff("", identity.RoleOwner)
	ctx := as(t.Context(), boss, "boss@contoh.com")
	forIbu := e.invite(ctx, "ibu@contoh.com", identity.RoleKitchen)
	forBoss := e.invite(ctx, "boss@contoh.com", identity.RoleKitchen)
	ibu := uuid.New()

	if _, err := e.svc.Accept(t.Context(), forIbu.Token); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Errorf("without signing in: error = %v, want ErrUnauthenticated", err)
	}
	for _, tt := range []struct {
		name  string
		ctx   context.Context
		token string
		want  string
	}{
		{"signed in with WhatsApp", as(t.Context(), ibu, ""), forIbu.Token, "email_required"},
		{"unknown token", as(t.Context(), ibu, "ibu@contoh.com"), "bukan-token", "invite_invalid"},
		{"empty token", as(t.Context(), ibu, "ibu@contoh.com"), "  ", "invite_invalid"},
		{"another email", as(t.Context(), ibu, "lain@contoh.com"), forIbu.Token, "invite_other_email"},
		{"already staff", as(t.Context(), boss, "boss@contoh.com"), forBoss.Token, "already_staff"},
	} {
		if _, err := e.svc.Accept(tt.ctx, tt.token); reason(err) != tt.want {
			t.Errorf("%s: error = %v, want %s", tt.name, err, tt.want)
		}
	}
	if got := e.roles(boss); !slices.Equal(got, []identity.Role{identity.RoleOwner}) {
		t.Errorf("owner's roles after accepting their own invite = %v, want still [owner]", got)
	}

	// The email matches whatever its case in the token.
	if _, err := e.svc.Accept(as(t.Context(), ibu, "IBU@Contoh.com"), forIbu.Token); err != nil {
		t.Errorf("Accept() after the refusals error = %v, want the invite still usable", err)
	}
}

func TestStaff_InviteExpiresAfterSevenDays(t *testing.T) {
	e := newStaffEnv(t, dbtest.New(t), dbtest.DefaultTenantID)
	ctx := as(t.Context(), e.addStaff("", identity.RoleOwner), "")
	early := e.invite(ctx, "a@contoh.com", identity.RoleKitchen)
	late := e.invite(ctx, "b@contoh.com", identity.RoleKitchen)

	e.clk.Set(staffNow.Add(identity.InviteTTL - time.Microsecond))
	if _, err := e.svc.Accept(as(t.Context(), uuid.New(), "a@contoh.com"), early.Token); err != nil {
		t.Errorf("Accept() just before expiry error = %v", err)
	}
	e.clk.Set(staffNow.Add(identity.InviteTTL))
	if _, err := e.svc.Accept(as(t.Context(), uuid.New(), "b@contoh.com"), late.Token); reason(err) != "invite_invalid" {
		t.Errorf("Accept() at expiry error = %v, want invite_invalid", err)
	}
	if staff, err := e.svc.List(ctx); err != nil || len(staff.Invites) != 0 {
		t.Errorf("List() at expiry = %+v, %v; want no invites", staff, err)
	}

	// An expired invite does not block a new one.
	again := e.invite(ctx, "b@contoh.com", identity.RoleOwner)
	if _, err := e.svc.Accept(as(t.Context(), uuid.New(), "b@contoh.com"), again.Token); err != nil {
		t.Errorf("Accept() of a new invite after expiry error = %v", err)
	}
}

// The owner lost the link: inviting the email again gives a new link and
// the old one stops working.
func TestStaff_InviteAgainReplacesTheOpenInvite(t *testing.T) {
	e := newStaffEnv(t, dbtest.New(t), dbtest.DefaultTenantID)
	boss := e.addStaff("", identity.RoleOwner)
	ctx := as(t.Context(), boss, "")
	first := e.invite(ctx, "ibu@contoh.com", identity.RoleKitchen)
	second := e.invite(ctx, "ibu@contoh.com", identity.RoleOwner)

	staff, err := e.svc.List(ctx)
	noErr(t, err)
	if len(staff.Invites) != 1 || staff.Invites[0].ID != second.Invite.ID {
		t.Errorf("List() = %+v, want only the second invite", staff.Invites)
	}
	ibu := uuid.New()
	if _, err := e.svc.Accept(as(t.Context(), ibu, "ibu@contoh.com"), first.Token); reason(err) != "invite_invalid" {
		t.Errorf("Accept(first link) error = %v, want invite_invalid", err)
	}
	if m, err := e.svc.Accept(as(t.Context(), ibu, "ibu@contoh.com"), second.Token); err != nil || !slices.Equal(m.Roles, []identity.Role{identity.RoleOwner}) {
		t.Errorf("Accept(second link) = %+v, %v; want the second invite's role", m, err)
	}
	var replaced string
	noErr(t, e.d.Pool().QueryRow(t.Context(),
		"select before->'replaced_invites'->>0 from audit_log where action = 'identity.staff.invited' and entity_id = $1", second.Invite.ID).Scan(&replaced))
	if replaced != first.Invite.ID.String() {
		t.Errorf("audit of the second invite names replaced %q, want %s", replaced, first.Invite.ID)
	}
}

func TestStaff_InviteValidates(t *testing.T) {
	e := newStaffEnv(t, dbtest.New(t), dbtest.DefaultTenantID)
	ctx := as(t.Context(), e.addStaff("", identity.RoleOwner), "")
	e.addStaff("ibu@contoh.com", identity.RoleKitchen)

	for _, tt := range []struct {
		name     string
		in       identity.StaffInviteInput
		field    string
		conflict bool
	}{
		{"no email", identity.StaffInviteInput{Email: " ", Role: identity.RoleKitchen}, "email", false},
		{"not an email", identity.StaffInviteInput{Email: "ibu.contoh.com", Role: identity.RoleKitchen}, "email", false},
		{"a name and an address", identity.StaffInviteInput{Email: "Ibu <ibu2@contoh.com>", Role: identity.RoleKitchen}, "email", false},
		{"not ASCII", identity.StaffInviteInput{Email: "ibü@contoh.com", Role: identity.RoleKitchen}, "email", false},
		{"no role", identity.StaffInviteInput{Email: "baru@contoh.com"}, "role", false},
		{"unknown role", identity.StaffInviteInput{Email: "baru@contoh.com", Role: "admin"}, "role", false},
		{"already staff, any case", identity.StaffInviteInput{Email: "IBU@contoh.com", Role: identity.RoleOwner}, "email", true},
	} {
		_, err := e.svc.Invite(ctx, tt.in)
		if fields, conflict := fieldErrors(err); fields[tt.field] == "" || conflict != tt.conflict {
			t.Errorf("%s: error = %v, want a message for %s (conflict %v)", tt.name, err, tt.field, tt.conflict)
		}
	}
	var n int
	noErr(t, e.d.Pool().QueryRow(t.Context(), "select count(*) from staff_invites").Scan(&n))
	if n != 0 {
		t.Errorf("%d invites stored after refused invites, want 0", n)
	}
}

func TestStaff_RevokeInvite(t *testing.T) {
	e := newStaffEnv(t, dbtest.New(t), dbtest.DefaultTenantID)
	boss := e.addStaff("", identity.RoleOwner)
	ctx := as(t.Context(), boss, "")
	issued := e.invite(ctx, "ibu@contoh.com", identity.RoleKitchen)

	noErr(t, e.svc.RevokeInvite(ctx, issued.Invite.ID))
	if _, err := e.svc.Accept(as(t.Context(), uuid.New(), "ibu@contoh.com"), issued.Token); reason(err) != "invite_invalid" {
		t.Errorf("Accept() after revoking error = %v, want invite_invalid", err)
	}
	if staff, err := e.svc.List(ctx); err != nil || len(staff.Invites) != 0 {
		t.Errorf("List() after revoking = %+v, %v; want no invites", staff, err)
	}
	if err := e.svc.RevokeInvite(ctx, issued.Invite.ID); !errors.Is(err, identity.ErrNotFound) {
		t.Errorf("revoking again: error = %v, want ErrNotFound", err)
	}
	if err := e.svc.RevokeInvite(ctx, uuid.New()); !errors.Is(err, identity.ErrNotFound) {
		t.Errorf("revoking an unknown invite: error = %v, want ErrNotFound", err)
	}
	if fields, _ := fieldErrors(e.svc.RevokeInvite(ctx, uuid.Nil)); fields["invite_id"] == "" {
		t.Errorf("revoking no invite: fields = %v, want invite_id", fields)
	}
	if got := e.audited(boss); !slices.Equal(got, []string{"identity.staff.invite_revoked", "identity.staff.invited"}) {
		t.Errorf("audit = %v, want the invite and its revocation", got)
	}
}

func TestStaff_SetRoleAndRemove(t *testing.T) {
	e := newStaffEnv(t, dbtest.New(t), dbtest.DefaultTenantID)
	boss := e.addStaff("", identity.RoleOwner)
	ibu := e.addStaff("ibu@contoh.com", identity.RoleKitchen)
	asBoss, asIbu := as(t.Context(), boss, ""), as(t.Context(), ibu, "ibu@contoh.com")
	e.clk.Advance(time.Hour)

	m, err := e.svc.SetRole(asBoss, ibu, identity.RoleOwner)
	noErr(t, err)
	if !slices.Equal(m.Roles, []identity.Role{identity.RoleOwner}) || !m.Since.Equal(staffNow) || m.Email != "ibu@contoh.com" {
		t.Errorf("SetRole(ibu, owner) = %+v, want owner, still staff since %s", m, staffNow)
	}
	if got := e.roles(ibu); !slices.Equal(got, []identity.Role{identity.RoleOwner}) {
		t.Errorf("ibu's roles = %v, want [owner]", got)
	}
	// The same role again changes nothing and records nothing.
	_, err = e.svc.SetRole(asBoss, ibu, identity.RoleOwner)
	noErr(t, err)
	if got := e.audited(boss); !slices.Equal(got, []string{"identity.staff.role_changed"}) {
		t.Errorf("audit after setting the same role twice = %v, want one change", got)
	}

	// With two owners, one may step down; then the other is the last.
	_, err = e.svc.SetRole(asBoss, boss, identity.RoleKitchen)
	noErr(t, err)
	if _, err := e.svc.SetRole(asIbu, ibu, identity.RoleKitchen); reason(err) != "last_owner" {
		t.Errorf("the last owner stepping down: error = %v, want last_owner", err)
	}
	if err := e.svc.Remove(asIbu, ibu); reason(err) != "last_owner" {
		t.Errorf("removing the last owner: error = %v, want last_owner", err)
	}
	if got := e.roles(ibu); !slices.Equal(got, []identity.Role{identity.RoleOwner}) {
		t.Errorf("the last owner's roles = %v, want still [owner]", got)
	}

	noErr(t, e.svc.Remove(asIbu, boss))
	if got := e.roles(boss); len(got) != 0 {
		t.Errorf("removed staff roles = %v, want none", got)
	}
	staff, err := e.svc.List(asIbu)
	noErr(t, err)
	if len(staff.Members) != 1 || staff.Members[0].AuthUserID != ibu {
		t.Errorf("List() after removing = %+v, want only ibu", staff.Members)
	}
	if _, err := e.svc.SetRole(asIbu, boss, identity.RoleKitchen); !errors.Is(err, identity.ErrNotFound) {
		t.Errorf("SetRole(removed) error = %v, want ErrNotFound", err)
	}
	if err := e.svc.Remove(asIbu, boss); !errors.Is(err, identity.ErrNotFound) {
		t.Errorf("Remove(removed) error = %v, want ErrNotFound", err)
	}
	_, err = e.svc.SetRole(asIbu, uuid.Nil, "")
	if fields, _ := fieldErrors(err); fields["auth_user_id"] == "" || fields["role"] == "" {
		t.Errorf("SetRole(nothing) fields = %v, want auth_user_id and role", fields)
	}
	if fields, _ := fieldErrors(e.svc.Remove(asIbu, uuid.Nil)); fields["auth_user_id"] == "" {
		t.Errorf("Remove(nothing) fields = %v, want auth_user_id", fields)
	}
	if got := e.audited(ibu); !slices.Equal(got, []string{"identity.staff.removed"}) {
		t.Errorf("ibu's audit = %v, want the removal only: refused changes record nothing", got)
	}
}

// Staff added by SQL may hold both roles; setting one leaves only that one.
func TestStaff_SetRoleLeavesOneRole(t *testing.T) {
	d := dbtest.New(t)
	e := newStaffEnv(t, d, dbtest.DefaultTenantID)
	boss := e.addStaff("", identity.RoleOwner)
	both := uuid.New()
	dbtest.AddStaff(t, d, e.tenant, both, "owner")
	dbtest.AddStaff(t, d, e.tenant, both, "kitchen")

	m, err := e.svc.SetRole(as(t.Context(), boss, ""), both, identity.RoleKitchen)
	noErr(t, err)
	if !slices.Equal(m.Roles, []identity.Role{identity.RoleKitchen}) || !slices.Equal(e.roles(both), m.Roles) {
		t.Errorf("SetRole(kitchen) = %+v, roles %v; want only kitchen", m, e.roles(both))
	}
}

// Someone who stays owner keeps the invites they made: whether a role may
// invite does not depend on how its holder signed in.
func TestStaff_SetRoleToOwnerKeepsTheirInvites(t *testing.T) {
	d := dbtest.New(t)
	e := newStaffEnv(t, d, dbtest.DefaultTenantID)
	boss, both := e.addStaff("", identity.RoleOwner), uuid.New()
	dbtest.AddStaff(t, d, e.tenant, both, "owner")
	dbtest.AddStaff(t, d, e.tenant, both, "kitchen")
	made := e.invite(as(t.Context(), both, ""), "ibu@contoh.com", identity.RoleKitchen)

	_, err := e.svc.SetRole(as(t.Context(), boss, ""), both, identity.RoleOwner)
	noErr(t, err)

	if _, err := e.svc.Accept(as(t.Context(), uuid.New(), "ibu@contoh.com"), made.Token); err != nil {
		t.Errorf("accepting the invite of someone still owner: error = %v, want nil", err)
	}
}

func TestStaff_OnlyOwnersManageStaff(t *testing.T) {
	e := newStaffEnv(t, dbtest.New(t), dbtest.DefaultTenantID)
	boss := e.addStaff("", identity.RoleOwner)
	cook := e.addStaff("ibu@contoh.com", identity.RoleKitchen)
	issued := e.invite(as(t.Context(), boss, ""), "baru@contoh.com", identity.RoleKitchen)

	calls := map[string]func(ctx context.Context) error{
		"List": func(ctx context.Context) error { _, err := e.svc.List(ctx); return err },
		"Invite": func(ctx context.Context) error {
			_, err := e.svc.Invite(ctx, identity.StaffInviteInput{Email: "x@contoh.com", Role: identity.RoleOwner})
			return err
		},
		"RevokeInvite": func(ctx context.Context) error { return e.svc.RevokeInvite(ctx, issued.Invite.ID) },
		"SetRole":      func(ctx context.Context) error { _, err := e.svc.SetRole(ctx, cook, identity.RoleOwner); return err },
		"Remove":       func(ctx context.Context) error { return e.svc.Remove(ctx, boss) },
	}
	for name, call := range calls {
		if err := call(as(t.Context(), cook, "ibu@contoh.com")); !errors.Is(err, identity.ErrForbidden) {
			t.Errorf("kitchen %s: error = %v, want ErrForbidden", name, err)
		}
		if err := call(as(t.Context(), uuid.New(), "")); !errors.Is(err, identity.ErrForbidden) {
			t.Errorf("customer %s: error = %v, want ErrForbidden", name, err)
		}
		if err := call(t.Context()); !errors.Is(err, identity.ErrUnauthenticated) {
			t.Errorf("anonymous %s: error = %v, want ErrUnauthenticated", name, err)
		}
	}
	staff, err := e.svc.List(as(t.Context(), boss, ""))
	noErr(t, err)
	if len(staff.Members) != 2 || len(staff.Invites) != 1 || !slices.Equal(e.roles(cook), []identity.Role{identity.RoleKitchen}) {
		t.Errorf("after refused calls: %+v; want both staff unchanged and the invite open", staff)
	}
}

func TestStaff_TenantsAreSeparate(t *testing.T) {
	d := dbtest.New(t)
	shop := newStaffEnv(t, d, dbtest.DefaultTenantID)
	other := newStaffEnv(t, d, dbtest.CreateTenant(t, d, "Toko Lain"))
	boss := shop.addStaff("", identity.RoleOwner)
	ibu := shop.addStaff("ibu@contoh.com", identity.RoleKitchen)
	stranger := other.addStaff("", identity.RoleOwner)
	asStranger := as(t.Context(), stranger, "")
	issued := shop.invite(as(t.Context(), boss, ""), "baru@contoh.com", identity.RoleKitchen)

	staff, err := other.svc.List(asStranger)
	noErr(t, err)
	if len(staff.Members) != 1 || staff.Members[0].AuthUserID != stranger || len(staff.Invites) != 0 {
		t.Errorf("other shop's List() = %+v, want only its own owner", staff)
	}
	if _, err := other.svc.SetRole(asStranger, ibu, identity.RoleOwner); !errors.Is(err, identity.ErrNotFound) {
		t.Errorf("SetRole(another shop's staff) error = %v, want ErrNotFound", err)
	}
	if err := other.svc.Remove(asStranger, ibu); !errors.Is(err, identity.ErrNotFound) {
		t.Errorf("Remove(another shop's staff) error = %v, want ErrNotFound", err)
	}
	if err := other.svc.RevokeInvite(asStranger, issued.Invite.ID); !errors.Is(err, identity.ErrNotFound) {
		t.Errorf("RevokeInvite(another shop's invite) error = %v, want ErrNotFound", err)
	}
	if _, err := other.svc.Accept(as(t.Context(), uuid.New(), "baru@contoh.com"), issued.Token); reason(err) != "invite_invalid" {
		t.Errorf("accepting another shop's invite: error = %v, want invite_invalid", err)
	}
	// An email is staff per shop.
	other.invite(asStranger, "ibu@contoh.com", identity.RoleKitchen)
	if got := shop.roles(ibu); !slices.Equal(got, []identity.Role{identity.RoleKitchen}) {
		t.Errorf("ibu's roles = %v, want still [kitchen]", got)
	}
}

// Changes in one shop leave someone who is staff in both shops, their
// invites, and the other shop's owners as they were.
func TestStaff_ChangesStayInTheirShop(t *testing.T) {
	d := dbtest.New(t)
	shop := newStaffEnv(t, d, dbtest.DefaultTenantID)
	other := newStaffEnv(t, d, dbtest.CreateTenant(t, d, "Toko Lain"))
	boss := shop.addStaff("", identity.RoleOwner)
	stranger := other.addStaff("", identity.RoleOwner)
	asStranger := as(t.Context(), stranger, "")
	both := uuid.New()
	dbtest.AddStaff(t, d, shop.tenant, both, "owner")
	dbtest.AddStaff(t, d, other.tenant, both, "owner")
	byBoth := shop.invite(as(t.Context(), both, ""), "x@contoh.com", identity.RoleKitchen)
	byBoss := shop.invite(as(t.Context(), boss, ""), "baru@contoh.com", identity.RoleKitchen)

	// The other shop demotes, then removes them; and invites the same email
	// twice, replacing its own invite.
	_, err := other.svc.SetRole(asStranger, both, identity.RoleKitchen)
	noErr(t, err)
	noErr(t, other.svc.Remove(asStranger, both))
	other.invite(asStranger, "baru@contoh.com", identity.RoleOwner)
	other.invite(asStranger, "baru@contoh.com", identity.RoleOwner)

	if got := shop.roles(both); !slices.Equal(got, []identity.Role{identity.RoleOwner}) {
		t.Errorf("roles in this shop = %v, want still [owner]", got)
	}
	staff, err := shop.svc.List(as(t.Context(), boss, ""))
	noErr(t, err)
	if len(staff.Members) != 2 || len(staff.Invites) != 2 {
		t.Errorf("this shop's List() = %+v, want both owners and both invites", staff)
	}
	for _, issued := range []identity.IssuedInvite{byBoth, byBoss} {
		if _, err := shop.svc.Accept(as(t.Context(), uuid.New(), issued.Invite.Email), issued.Token); err != nil {
			t.Errorf("accepting this shop's invite for %s: error = %v", issued.Invite.Email, err)
		}
	}

	// The owners of this shop do not count for the other one.
	if _, err := other.svc.SetRole(asStranger, stranger, identity.RoleKitchen); reason(err) != "last_owner" {
		t.Errorf("the other shop's only owner stepping down: error = %v, want last_owner", err)
	}
}

// holdStaffLock takes the tenant's staff lock in a transaction of its own
// and returns it, so a test can change staff while a service call waits.
func holdStaffLock(t *testing.T, d *db.DB, tenant uuid.UUID) (exec func(sql string, args ...any), release func()) {
	t.Helper()
	tx, err := d.Pool().Begin(t.Context())
	noErr(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	_, err = tx.Exec(t.Context(), "select pg_advisory_xact_lock(hashtextextended('staff:' || $1::text, 0))", tenant.String())
	noErr(t, err)
	exec = func(sql string, args ...any) {
		t.Helper()
		_, err := tx.Exec(t.Context(), sql, args...)
		noErr(t, err)
	}
	return exec, func() { noErr(t, tx.Commit(t.Context())) }
}

// waitForLockWaiters returns once n sessions wait for an advisory lock.
func waitForLockWaiters(t *testing.T, d *db.DB, n int) {
	t.Helper()
	for range 1000 { // 10 seconds
		var waiting int
		noErr(t, d.Pool().QueryRow(t.Context(),
			`select count(*) from pg_locks
			 where locktype = 'advisory' and not granted
			   and database = (select oid from pg_database where datname = current_database())`).Scan(&waiting))
		if waiting >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fewer than %d sessions waited for the staff lock: the change did not take it", n)
}

// The last-owner check reads after the lock: an owner stepping down while
// the other owner's demotion commits is refused.
func TestStaff_LastOwnerCheckWaitsForTheLock(t *testing.T) {
	d := dbtest.New(t)
	e := newStaffEnv(t, d, dbtest.DefaultTenantID)
	a := e.addStaff("", identity.RoleOwner)
	b := e.addStaff("", identity.RoleOwner)
	exec, release := holdStaffLock(t, d, e.tenant)

	done := make(chan error, 1)
	go func() {
		_, err := e.svc.SetRole(as(t.Context(), a, ""), a, identity.RoleKitchen)
		done <- err
	}()
	waitForLockWaiters(t, d, 1)
	exec("update staff_roles set role = 'kitchen' where tenant_id = $1 and auth_user_id = $2", e.tenant, b)
	release()

	if err := <-done; reason(err) != "last_owner" {
		t.Errorf("stepping down after the other owner did: error = %v, want last_owner", err)
	}
}

// An owner's change that was waiting for the lock while another owner
// removed or demoted them is refused: their role was read before.
func TestStaff_ExOwnerCannotFinishAChange(t *testing.T) {
	left := map[string]string{
		"removed": "delete from staff_members where tenant_id = $1 and auth_user_id = $2",
		"demoted": "update staff_roles set role = 'kitchen' where tenant_id = $1 and auth_user_id = $2",
	}
	changes := map[string]func(e *staffEnv, ctx context.Context, cook, invite uuid.UUID) error{
		"set role": func(e *staffEnv, ctx context.Context, cook, _ uuid.UUID) error {
			_, err := e.svc.SetRole(ctx, cook, identity.RoleOwner)
			return err
		},
		"remove": func(e *staffEnv, ctx context.Context, cook, _ uuid.UUID) error {
			return e.svc.Remove(ctx, cook)
		},
		"invite": func(e *staffEnv, ctx context.Context, _, _ uuid.UUID) error {
			_, err := e.svc.Invite(ctx, identity.StaffInviteInput{Email: "b2@contoh.com", Role: identity.RoleOwner})
			return err
		},
		"revoke invite": func(e *staffEnv, ctx context.Context, _, invite uuid.UUID) error {
			return e.svc.RevokeInvite(ctx, invite)
		},
	}
	for how, leave := range left {
		for name, change := range changes {
			t.Run(name+" after being "+how, func(t *testing.T) {
				d := dbtest.New(t)
				e := newStaffEnv(t, d, dbtest.DefaultTenantID)
				asA := as(t.Context(), e.addStaff("", identity.RoleOwner), "")
				b := e.addStaff("", identity.RoleOwner)
				cook := e.addStaff("ibu@contoh.com", identity.RoleKitchen)
				open := e.invite(asA, "baru@contoh.com", identity.RoleKitchen).Invite.ID
				exec, release := holdStaffLock(t, d, e.tenant)

				done := make(chan error, 1)
				go func() { done <- change(e, as(t.Context(), b, ""), cook, open) }()
				waitForLockWaiters(t, d, 1)
				exec(leave, e.tenant, b)
				release()

				if err := <-done; !errors.Is(err, identity.ErrForbidden) {
					t.Errorf("the waiting change: error = %v, want ErrForbidden", err)
				}
				if got := e.roles(cook); !slices.Equal(got, []identity.Role{identity.RoleKitchen}) {
					t.Errorf("cook's roles = %v, want still [kitchen]", got)
				}
				staff, err := e.svc.List(asA)
				noErr(t, err)
				if len(staff.Invites) != 1 || staff.Invites[0].ID != open {
					t.Errorf("open invites = %+v, want still only a's", staff.Invites)
				}
			})
		}
	}
}

// Two owners stepping down at once leave one owner.
func TestStaff_ConcurrentStepDownsKeepAnOwner(t *testing.T) {
	d := dbtest.New(t)
	e := newStaffEnv(t, d, dbtest.DefaultTenantID)
	for range 10 {
		a := e.addStaff("", identity.RoleOwner)
		b := e.addStaff("", identity.RoleOwner)
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, user := range []uuid.UUID{a, b} {
			wg.Go(func() {
				_, errs[i] = e.svc.SetRole(as(t.Context(), user, ""), user, identity.RoleKitchen)
			})
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) || reason(errors.Join(errs...)) != "last_owner" {
			t.Fatalf("two owners stepping down: errors %v, want one to succeed and one last_owner", errs)
		}
		// Clean up so the next round's pair are the only owners.
		_, err := d.Pool().Exec(t.Context(), "delete from staff_members where tenant_id = $1", e.tenant)
		noErr(t, err)
	}
}

// The same link opened twice at once makes staff once, and the other
// request hears the invite is used, not an internal error.
func TestStaff_ConcurrentAcceptsUseTheInviteOnce(t *testing.T) {
	d := dbtest.New(t)
	e := newStaffEnv(t, d, dbtest.DefaultTenantID)
	issued := e.invite(as(t.Context(), e.addStaff("", identity.RoleOwner), ""), "ibu@contoh.com", identity.RoleKitchen)
	ibu := uuid.New()
	_, release := holdStaffLock(t, d, e.tenant)

	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = e.svc.Accept(as(t.Context(), ibu, "ibu@contoh.com"), issued.Token)
		})
	}
	waitForLockWaiters(t, d, len(errs))
	release()
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case reason(err) != "invite_invalid":
			t.Errorf("a losing accept: error = %v, want invite_invalid", err)
		}
	}
	if ok != 1 {
		t.Errorf("%d accepts succeeded, want exactly 1 (errors %v)", ok, errs)
	}
}

// An owner who is removed or demoted takes their open invites with them, so
// they cannot get back in through a link they sent themselves.
func TestStaff_InvitesGoWithTheirOwner(t *testing.T) {
	for name, leave := range map[string]func(e *staffEnv, ctx context.Context, owner uuid.UUID) error{
		"removed": func(e *staffEnv, ctx context.Context, owner uuid.UUID) error { return e.svc.Remove(ctx, owner) },
		"demoted": func(e *staffEnv, ctx context.Context, owner uuid.UUID) error {
			_, err := e.svc.SetRole(ctx, owner, identity.RoleKitchen)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newStaffEnv(t, dbtest.New(t), dbtest.DefaultTenantID)
			a := e.addStaff("", identity.RoleOwner)
			b := e.addStaff("", identity.RoleOwner)
			asA, asB := as(t.Context(), a, ""), as(t.Context(), b, "")
			byB := e.invite(asB, "b2@contoh.com", identity.RoleOwner)
			byA := e.invite(asA, "ibu@contoh.com", identity.RoleKitchen)

			noErr(t, leave(e, asA, b))

			if _, err := e.svc.Accept(as(t.Context(), uuid.New(), "b2@contoh.com"), byB.Token); reason(err) != "invite_invalid" {
				t.Errorf("accepting b's invite after b %s: error = %v, want invite_invalid", name, err)
			}
			staff, err := e.svc.List(asA)
			noErr(t, err)
			if len(staff.Invites) != 1 || staff.Invites[0].ID != byA.Invite.ID {
				t.Errorf("open invites = %+v, want only a's", staff.Invites)
			}
			var revokedBy uuid.UUID
			noErr(t, e.d.Pool().QueryRow(t.Context(),
				"select actor_id from audit_log where action = 'identity.staff.invite_revoked' and entity_id = $1", byB.Invite.ID).Scan(&revokedBy))
			if revokedBy != a {
				t.Errorf("b's invite revoked by %s in the audit, want a", revokedBy)
			}
		})
	}
}

// A token that matches nothing is refused at once, without waiting for the
// staff lock: anyone signed in can send guesses.
func TestStaff_UnknownTokenSkipsTheLock(t *testing.T) {
	d := dbtest.New(t)
	e := newStaffEnv(t, d, dbtest.DefaultTenantID)
	_, release := holdStaffLock(t, d, e.tenant)
	defer release()

	done := make(chan error, 1)
	go func() {
		_, err := e.svc.Accept(as(t.Context(), uuid.New(), "tebak@contoh.com"), "TEBAKANACAKYANGTIDAKADA234")
		done <- err
	}()
	select {
	case err := <-done:
		if reason(err) != "invite_invalid" {
			t.Errorf("Accept(unknown token) error = %v, want invite_invalid", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Accept(unknown token) waited for the staff lock")
	}
}
