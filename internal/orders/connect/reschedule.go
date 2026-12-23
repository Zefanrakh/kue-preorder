package connect

import (
	"context"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	catalogv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/catalog/v1"
	ordersv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/orders/v1"
	"github.com/Zefanrakh/kue-preorder/internal/catalog"
	"github.com/Zefanrakh/kue-preorder/internal/orders"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
	"github.com/Zefanrakh/kue-preorder/internal/platform/rpcerr"
)

// PreviewReschedule implements ordersv1connect.OrderAdminServiceHandler.
func (h *AdminHandler) PreviewReschedule(ctx context.Context, req *connect.Request[ordersv1.PreviewRescheduleRequest]) (*connect.Response[ordersv1.PreviewRescheduleResponse], error) {
	move, err := moveFromProto(req.Msg.GetMove())
	if err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	p, err := h.admin.PreviewReschedule(ctx, req.Msg.GetCodes(), move)
	if err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	out := &ordersv1.PreviewRescheduleResponse{
		Orders: rescheduledToProto(p.Orders), Batches: make([]*ordersv1.BatchChange, len(p.Batches)),
		Customers: p.Customers, PaidIdr: p.PaidIDR,
	}
	for i, b := range p.Batches {
		out.Batches[i] = &ordersv1.BatchChange{Date: b.Date.String(), Leaving: b.Leaving, Joining: b.Joining}
	}
	out.Perishables = make([]*ordersv1.PerishableRisk, len(p.Perishables))
	for i, r := range p.Perishables {
		out.Perishables[i] = &ordersv1.PerishableRisk{
			BatchDate: r.BatchDate.String(), NewProductionDate: r.NewProductionDate.String(),
			IngredientId: r.IngredientID.String(), IngredientName: r.Name, BaseUnit: baseUnits[r.BaseUnit],
			Quantity: r.Qty, Reason: perishableReasons[r.Reason],
		}
		if r.StopsAt != nil {
			out.Perishables[i].StopsAt = timestamppb.New(*r.StopsAt)
		}
	}
	return connect.NewResponse(out), nil
}

var perishableReasons = map[orders.PerishableReason]ordersv1.PerishableReason{
	orders.PerishableExpires:     ordersv1.PerishableReason_PERISHABLE_REASON_EXPIRES,
	orders.PerishableCheckLapses: ordersv1.PerishableReason_PERISHABLE_REASON_CHECK_LAPSES,
	orders.PerishableOrdered:     ordersv1.PerishableReason_PERISHABLE_REASON_ORDERED,
	orders.PerishableFreshOnly:   ordersv1.PerishableReason_PERISHABLE_REASON_FRESH_ONLY,
}

var baseUnits = map[catalog.BaseUnit]catalogv1.BaseUnit{
	catalog.Gram:       catalogv1.BaseUnit_BASE_UNIT_GRAM,
	catalog.Millilitre: catalogv1.BaseUnit_BASE_UNIT_MILLILITRE,
	catalog.Piece:      catalogv1.BaseUnit_BASE_UNIT_PIECE,
}

// RescheduleOrders implements ordersv1connect.OrderAdminServiceHandler.
func (h *AdminHandler) RescheduleOrders(ctx context.Context, req *connect.Request[ordersv1.RescheduleOrdersRequest]) (*connect.Response[ordersv1.RescheduleOrdersResponse], error) {
	m := req.Msg
	var ids rpcerr.IDs
	in := orders.RescheduleRequest{
		IdempotencyKey: ids.Parse("idempotency_key", m.GetIdempotencyKey()),
		Reason:         rescheduleReasons[m.GetReason()], Text: m.GetReasonText(),
	}
	move, err := moveFromProto(m.GetMove())
	if err := apperr.Join(ids.Err(), err); err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	in.Move = move
	for _, o := range m.GetOrders() {
		it := orders.RescheduleItem{Code: o.GetCode()}
		// A time no calendar has is left zero, which the service refuses.
		if o.GetPickupAt().IsValid() {
			it.PickupAt = o.GetPickupAt().AsTime()
		}
		in.Items = append(in.Items, it)
	}
	moved, err := h.admin.Reschedule(ctx, in)
	if err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	return connect.NewResponse(&ordersv1.RescheduleOrdersResponse{Orders: rescheduledToProto(moved)}), nil
}

// rescheduleReasons maps an unspecified reason to "", which Reschedule
// refuses in its own words.
var rescheduleReasons = map[ordersv1.RescheduleReason]orders.RescheduleReason{
	ordersv1.RescheduleReason_RESCHEDULE_REASON_SHOP_CLOSED: orders.RescheduleShopClosed,
	ordersv1.RescheduleReason_RESCHEDULE_REASON_INGREDIENTS: orders.RescheduleIngredients,
	ordersv1.RescheduleReason_RESCHEDULE_REASON_EQUIPMENT:   orders.RescheduleEquipment,
	ordersv1.RescheduleReason_RESCHEDULE_REASON_ILLNESS:     orders.RescheduleIllness,
	ordersv1.RescheduleReason_RESCHEDULE_REASON_OTHER:       orders.RescheduleOther,
}

// moveFromProto leaves an unset move zero, which the service refuses.
func moveFromProto(m *ordersv1.RescheduleMove) (orders.Move, error) {
	switch to := m.GetTo().(type) {
	case *ordersv1.RescheduleMove_ShiftDays:
		return orders.Move{ShiftDays: to.ShiftDays}, nil
	case *ordersv1.RescheduleMove_NewDate:
		d, err := clock.ParseDate(to.NewDate)
		if err != nil {
			return orders.Move{}, &apperr.ValidationError{Fields: map[string]string{"move": "Tanggal tidak valid, tulis seperti 2026-10-05."}}
		}
		return orders.Move{NewDate: &d}, nil
	default:
		return orders.Move{}, nil
	}
}

func rescheduledToProto(list []orders.RescheduledOrder) []*ordersv1.RescheduledOrder {
	out := make([]*ordersv1.RescheduledOrder, len(list))
	for i, o := range list {
		out[i] = &ordersv1.RescheduledOrder{
			Code: o.Code, CustomerName: o.CustomerName, CustomerPhone: o.CustomerPhone, Status: orderStatuses[o.Status],
			OldPickupAt: timestamppb.New(o.OldPickupAt), NewPickupAt: timestamppb.New(o.NewPickupAt),
			OldProductionDate: o.OldProductionDate.String(), NewProductionDate: o.NewProductionDate.String(), PaidIdr: o.PaidIDR,
		}
		if o.Problem != nil {
			out[i].Problem = &ordersv1.RescheduleProblem{Reason: o.Problem.Reason, Message: o.Problem.Message}
		}
	}
	return out
}
