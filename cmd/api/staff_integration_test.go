//go:build integration

package main

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	identityv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/identity/v1"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/identity/v1/identityv1connect"
	validationv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/validation/v1"
	"github.com/Zefanrakh/kue-preorder/internal/identity/identitytest"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

// staffClient signs user in with an email, password and second factor, as an
// owner does (§8), and returns their StaffService client.
func (w *wired) staffClient(t *testing.T, user uuid.UUID, email string) identityv1connect.StaffServiceClient {
	t.Helper()
	claims := identitytest.Claims(user, w.clock.Now())
	claims["email"], claims["aal"] = email, "aal2"
	token := w.issuer.Sign(t, claims)
	auth := connect.WithInterceptors(connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			req.Header().Set("Authorization", "Bearer "+token)
			return next(ctx, req)
		}
	}))
	return identityv1connect.NewStaffServiceClient(w.http, w.url, auth)
}

func code(err error) connect.Code {
	var cerr *connect.Error
	if errors.As(err, &cerr) {
		return cerr.Code()
	}
	return 0
}

func fieldError(err error, field string) string {
	var cerr *connect.Error
	if !errors.As(err, &cerr) {
		return ""
	}
	for _, d := range cerr.Details() {
		if v, _ := d.Value(); v != nil {
			if fe, ok := v.(*validationv1.FieldErrors); ok {
				return fe.GetFields()[field]
			}
		}
	}
	return ""
}

// The owner invites ibu over the API, ibu accepts with the token, and the
// owner then sees her; refusals reach the client with their Connect codes.
func TestStaffService(t *testing.T) {
	w := newWired(t)
	ctx := t.Context()
	boss, ibu := uuid.New(), uuid.New()
	dbtest.AddStaff(t, w.d, dbtest.DefaultTenantID, boss, "owner")
	owner := w.staffClient(t, boss, "boss@contoh.com")

	invited, err := owner.InviteStaff(ctx, connect.NewRequest(&identityv1.InviteStaffRequest{
		Email: "Ibu@Contoh.com", Role: identityv1.StaffRole_STAFF_ROLE_KITCHEN,
	}))
	noErr(t, err)
	inv := invited.Msg.GetInvite()
	if inv.GetEmail() != "ibu@contoh.com" || inv.GetRole() != identityv1.StaffRole_STAFF_ROLE_KITCHEN ||
		invited.Msg.GetToken() == "" || inv.GetExpiresAt().AsTime().Sub(inv.GetCreatedAt().AsTime()).Hours() != 7*24 {
		t.Errorf("InviteStaff() = %v, want a 7-day kitchen invite for ibu@contoh.com with a token", invited.Msg)
	}

	if _, err := w.staffClient(t, ibu, "lain@contoh.com").AcceptStaffInvite(ctx, connect.NewRequest(&identityv1.AcceptStaffInviteRequest{
		Token: invited.Msg.GetToken(),
	})); precondition(t, err) != "invite_other_email" {
		t.Errorf("accepting with another email: reason = %q, want invite_other_email", precondition(t, err))
	}
	accepted, err := w.staffClient(t, ibu, "ibu@contoh.com").AcceptStaffInvite(ctx, connect.NewRequest(&identityv1.AcceptStaffInviteRequest{
		Token: invited.Msg.GetToken(),
	}))
	noErr(t, err)
	if m := accepted.Msg.GetMember(); m.GetAuthUserId() != ibu.String() || m.GetEmail() != "ibu@contoh.com" ||
		len(m.GetRoles()) != 1 || m.GetRoles()[0] != identityv1.StaffRole_STAFF_ROLE_KITCHEN || m.GetSince() == nil {
		t.Errorf("AcceptStaffInvite() = %v, want ibu as kitchen", m)
	}

	listed, err := owner.ListStaff(ctx, connect.NewRequest(&identityv1.ListStaffRequest{}))
	noErr(t, err)
	if len(listed.Msg.GetMembers()) != 2 || len(listed.Msg.GetInvites()) != 0 {
		t.Errorf("ListStaff() = %v, want the owner and ibu, no invites", listed.Msg)
	}
	who, err := identityv1connect.NewIdentityServiceClient(w.http, w.url, w.bearer(t, ibu, "")).WhoAmI(ctx, connect.NewRequest(&identityv1.WhoAmIRequest{}))
	noErr(t, err)
	if roles := who.Msg.GetRoles(); len(roles) != 1 || roles[0] != identityv1.StaffRole_STAFF_ROLE_KITCHEN {
		t.Errorf("ibu's WhoAmI roles = %v, want [KITCHEN]", roles)
	}

	_, err = owner.InviteStaff(ctx, connect.NewRequest(&identityv1.InviteStaffRequest{Email: "ibu@contoh.com", Role: identityv1.StaffRole_STAFF_ROLE_OWNER}))
	if code(err) != connect.CodeAlreadyExists || fieldError(err, "email") == "" {
		t.Errorf("inviting staff again: error = %v, want AlreadyExists with a message on email", err)
	}
	_, err = owner.InviteStaff(ctx, connect.NewRequest(&identityv1.InviteStaffRequest{Email: "baru@contoh.com"}))
	if code(err) != connect.CodeInvalidArgument || fieldError(err, "role") == "" {
		t.Errorf("inviting without a role: error = %v, want InvalidArgument on role", err)
	}
	_, err = owner.SetStaffRole(ctx, connect.NewRequest(&identityv1.SetStaffRoleRequest{AuthUserId: "bukan-uuid", Role: identityv1.StaffRole_STAFF_ROLE_OWNER}))
	if code(err) != connect.CodeInvalidArgument || fieldError(err, "auth_user_id") == "" {
		t.Errorf("SetStaffRole(bukan-uuid): error = %v, want InvalidArgument on auth_user_id", err)
	}
	_, err = owner.RevokeStaffInvite(ctx, connect.NewRequest(&identityv1.RevokeStaffInviteRequest{InviteId: inv.GetId()}))
	if code(err) != connect.CodeNotFound {
		t.Errorf("revoking a used invite: error = %v, want NotFound", err)
	}
	_, err = owner.RemoveStaff(ctx, connect.NewRequest(&identityv1.RemoveStaffRequest{AuthUserId: boss.String()}))
	if precondition(t, err) != "last_owner" {
		t.Errorf("removing the last owner: reason = %q, want last_owner", precondition(t, err))
	}

	_, err = w.staffClient(t, ibu, "ibu@contoh.com").ListStaff(ctx, connect.NewRequest(&identityv1.ListStaffRequest{}))
	if code(err) != connect.CodePermissionDenied {
		t.Errorf("kitchen ListStaff: error = %v, want PermissionDenied", err)
	}
	_, err = identityv1connect.NewStaffServiceClient(w.http, w.url).ListStaff(ctx, connect.NewRequest(&identityv1.ListStaffRequest{}))
	if code(err) != connect.CodeUnauthenticated {
		t.Errorf("anonymous ListStaff: error = %v, want Unauthenticated", err)
	}

	promoted, err := owner.SetStaffRole(ctx, connect.NewRequest(&identityv1.SetStaffRoleRequest{AuthUserId: ibu.String(), Role: identityv1.StaffRole_STAFF_ROLE_OWNER}))
	noErr(t, err)
	if roles := promoted.Msg.GetMember().GetRoles(); len(roles) != 1 || roles[0] != identityv1.StaffRole_STAFF_ROLE_OWNER {
		t.Errorf("SetStaffRole(owner) roles = %v, want [OWNER]", roles)
	}
	_, err = owner.RemoveStaff(ctx, connect.NewRequest(&identityv1.RemoveStaffRequest{AuthUserId: boss.String()}))
	noErr(t, err)
	if _, err := owner.ListStaff(ctx, connect.NewRequest(&identityv1.ListStaffRequest{})); code(err) != connect.CodePermissionDenied {
		t.Errorf("ListStaff after removing yourself: error = %v, want PermissionDenied", err)
	}
}
