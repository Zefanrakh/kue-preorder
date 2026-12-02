package connect

import (
	"context"
	"log/slog"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	identityv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/identity/v1"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/identity/v1/identityv1connect"
	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/platform/rpcerr"
)

// StaffHandler serves kuepreorder.identity.v1.StaffService.
type StaffHandler struct {
	svc    *identity.StaffService
	logger *slog.Logger
}

var _ identityv1connect.StaffServiceHandler = (*StaffHandler)(nil)

// NewStaffHandler returns a handler backed by svc.
func NewStaffHandler(svc *identity.StaffService, logger *slog.Logger) *StaffHandler {
	return &StaffHandler{svc: svc, logger: logger}
}

// ListStaff implements identityv1connect.StaffServiceHandler.
func (h *StaffHandler) ListStaff(ctx context.Context, _ *connect.Request[identityv1.ListStaffRequest]) (*connect.Response[identityv1.ListStaffResponse], error) {
	staff, err := h.svc.List(ctx)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	res := &identityv1.ListStaffResponse{
		Members: make([]*identityv1.StaffMember, len(staff.Members)),
		Invites: make([]*identityv1.StaffInvite, len(staff.Invites)),
	}
	for i, m := range staff.Members {
		res.Members[i] = staffMemberToProto(m)
	}
	for i, inv := range staff.Invites {
		res.Invites[i] = staffInviteToProto(inv)
	}
	return connect.NewResponse(res), nil
}

// InviteStaff implements identityv1connect.StaffServiceHandler.
func (h *StaffHandler) InviteStaff(ctx context.Context, req *connect.Request[identityv1.InviteStaffRequest]) (*connect.Response[identityv1.InviteStaffResponse], error) {
	issued, err := h.svc.Invite(ctx, identity.StaffInviteInput{Email: req.Msg.GetEmail(), Role: roleFromProto(req.Msg.GetRole())})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return connect.NewResponse(&identityv1.InviteStaffResponse{Invite: staffInviteToProto(issued.Invite), Token: issued.Token}), nil
}

// RevokeStaffInvite implements identityv1connect.StaffServiceHandler.
func (h *StaffHandler) RevokeStaffInvite(ctx context.Context, req *connect.Request[identityv1.RevokeStaffInviteRequest]) (*connect.Response[identityv1.RevokeStaffInviteResponse], error) {
	var ids rpcerr.IDs
	id := ids.Parse("invite_id", req.Msg.GetInviteId())
	if err := ids.Err(); err != nil {
		return nil, h.fail(ctx, err)
	}
	if err := h.svc.RevokeInvite(ctx, id); err != nil {
		return nil, h.fail(ctx, err)
	}
	return connect.NewResponse(&identityv1.RevokeStaffInviteResponse{}), nil
}

// AcceptStaffInvite implements identityv1connect.StaffServiceHandler.
func (h *StaffHandler) AcceptStaffInvite(ctx context.Context, req *connect.Request[identityv1.AcceptStaffInviteRequest]) (*connect.Response[identityv1.AcceptStaffInviteResponse], error) {
	m, err := h.svc.Accept(ctx, req.Msg.GetToken())
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return connect.NewResponse(&identityv1.AcceptStaffInviteResponse{Member: staffMemberToProto(m)}), nil
}

// SetStaffRole implements identityv1connect.StaffServiceHandler.
func (h *StaffHandler) SetStaffRole(ctx context.Context, req *connect.Request[identityv1.SetStaffRoleRequest]) (*connect.Response[identityv1.SetStaffRoleResponse], error) {
	var ids rpcerr.IDs
	user := ids.Parse("auth_user_id", req.Msg.GetAuthUserId())
	if err := ids.Err(); err != nil {
		return nil, h.fail(ctx, err)
	}
	m, err := h.svc.SetRole(ctx, user, roleFromProto(req.Msg.GetRole()))
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return connect.NewResponse(&identityv1.SetStaffRoleResponse{Member: staffMemberToProto(m)}), nil
}

// RemoveStaff implements identityv1connect.StaffServiceHandler.
func (h *StaffHandler) RemoveStaff(ctx context.Context, req *connect.Request[identityv1.RemoveStaffRequest]) (*connect.Response[identityv1.RemoveStaffResponse], error) {
	var ids rpcerr.IDs
	user := ids.Parse("auth_user_id", req.Msg.GetAuthUserId())
	if err := ids.Err(); err != nil {
		return nil, h.fail(ctx, err)
	}
	if err := h.svc.Remove(ctx, user); err != nil {
		return nil, h.fail(ctx, err)
	}
	return connect.NewResponse(&identityv1.RemoveStaffResponse{}), nil
}

func (h *StaffHandler) fail(ctx context.Context, err error) error {
	return rpcerr.Wrap(ctx, h.logger, err, nil)
}

func staffMemberToProto(m identity.StaffMember) *identityv1.StaffMember {
	out := &identityv1.StaffMember{
		AuthUserId: m.AuthUserID.String(),
		Email:      m.Email,
		Roles:      make([]identityv1.StaffRole, len(m.Roles)),
		Since:      timestamppb.New(m.Since),
	}
	for i, role := range m.Roles {
		out.Roles[i] = toProtoRole(role)
	}
	return out
}

func staffInviteToProto(inv identity.StaffInvite) *identityv1.StaffInvite {
	return &identityv1.StaffInvite{
		Id:        inv.ID.String(),
		Email:     inv.Email,
		Role:      toProtoRole(inv.Role),
		CreatedAt: timestamppb.New(inv.CreatedAt),
		ExpiresAt: timestamppb.New(inv.ExpiresAt),
	}
}

// roleFromProto maps a proto role to the domain; UNSPECIFIED and unknown
// values become "", which the service refuses with a field error.
func roleFromProto(role identityv1.StaffRole) identity.Role {
	switch role {
	case identityv1.StaffRole_STAFF_ROLE_OWNER:
		return identity.RoleOwner
	case identityv1.StaffRole_STAFF_ROLE_KITCHEN:
		return identity.RoleKitchen
	default:
		return ""
	}
}
