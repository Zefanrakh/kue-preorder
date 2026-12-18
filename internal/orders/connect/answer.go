package connect

import (
	"context"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	ordersv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/orders/v1"
	"github.com/Zefanrakh/kue-preorder/internal/orders"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/rpcerr"
)

// AnswerReschedule implements ordersv1connect.CustomerOrderServiceHandler.
func (h *CustomerOrderHandler) AnswerReschedule(ctx context.Context, req *connect.Request[ordersv1.AnswerRescheduleRequest]) (*connect.Response[ordersv1.AnswerRescheduleResponse], error) {
	accept, err := answerFromProto(req.Msg.GetAnswer())
	if err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	o, err := h.checkout.AnswerMove(ctx, req.Msg.GetCode(), accept, seenFromProto(req.Msg.GetNewPickupAt()))
	if err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	return connect.NewResponse(&ordersv1.AnswerRescheduleResponse{Order: orderToProto(o)}), nil
}

// RecordRescheduleAnswer implements ordersv1connect.OrderAdminServiceHandler.
func (h *AdminHandler) RecordRescheduleAnswer(ctx context.Context, req *connect.Request[ordersv1.RecordRescheduleAnswerRequest]) (*connect.Response[ordersv1.RecordRescheduleAnswerResponse], error) {
	accept, err := answerFromProto(req.Msg.GetAnswer())
	if err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	o, err := h.admin.RecordAnswer(ctx, req.Msg.GetCode(), accept, seenFromProto(req.Msg.GetNewPickupAt()), req.Msg.GetNote())
	if err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	return connect.NewResponse(&ordersv1.RecordRescheduleAnswerResponse{Order: staffOrderToProto(o)}), nil
}

// ListRefundsOwed implements ordersv1connect.OrderAdminServiceHandler.
func (h *AdminHandler) ListRefundsOwed(ctx context.Context, _ *connect.Request[ordersv1.ListRefundsOwedRequest]) (*connect.Response[ordersv1.ListRefundsOwedResponse], error) {
	list, err := h.admin.RefundsOwed(ctx)
	if err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	out := make([]*ordersv1.OwedRefund, len(list))
	for i, r := range list {
		out[i] = &ordersv1.OwedRefund{
			Code: r.Code, CustomerName: r.CustomerName, CustomerPhone: r.CustomerPhone, AmountIdr: r.AmountIDR, Since: timestamppb.New(r.Since),
		}
	}
	return connect.NewResponse(&ordersv1.ListRefundsOwedResponse{Refunds: out}), nil
}

// RecordRefund implements ordersv1connect.OrderAdminServiceHandler.
func (h *AdminHandler) RecordRefund(ctx context.Context, req *connect.Request[ordersv1.RecordRefundRequest]) (*connect.Response[ordersv1.RecordRefundResponse], error) {
	m := req.Msg
	o, err := h.admin.RecordRefund(ctx, m.GetCode(), orders.RefundRecord{Reference: m.GetReference(), Note: m.GetNote(), ProofPath: m.GetProofPath()})
	if err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	return connect.NewResponse(&ordersv1.RecordRefundResponse{Order: staffOrderToProto(o)}), nil
}

// seenFromProto leaves an unset or impossible time zero, which the service
// refuses in its own words.
func seenFromProto(t *timestamppb.Timestamp) time.Time {
	if !t.IsValid() {
		return time.Time{}
	}
	return t.AsTime()
}

// answerFromProto takes the two answers a person can give.
func answerFromProto(a ordersv1.RescheduleAnswer) (accept bool, err error) {
	switch a {
	case ordersv1.RescheduleAnswer_RESCHEDULE_ANSWER_ACCEPTED:
		return true, nil
	case ordersv1.RescheduleAnswer_RESCHEDULE_ANSWER_DECLINED:
		return false, nil
	default:
		return false, &apperr.ValidationError{Fields: map[string]string{"answer": "Pilih terima jadwal baru, atau batalkan pesanan."}}
	}
}

var moveAnswers = map[orders.MoveAnswer]ordersv1.RescheduleAnswer{
	orders.MovePending:      ordersv1.RescheduleAnswer_RESCHEDULE_ANSWER_PENDING,
	orders.MoveAccepted:     ordersv1.RescheduleAnswer_RESCHEDULE_ANSWER_ACCEPTED,
	orders.MoveDeclined:     ordersv1.RescheduleAnswer_RESCHEDULE_ANSWER_DECLINED,
	orders.MoveAutoAccepted: ordersv1.RescheduleAnswer_RESCHEDULE_ANSWER_AUTO_ACCEPTED,
}

func moveToProto(m *orders.OrderMove) *ordersv1.Reschedule {
	if m == nil {
		return nil
	}
	out := &ordersv1.Reschedule{
		OldPickupAt: timestamppb.New(m.OldPickupAt), NewPickupAt: timestamppb.New(m.NewPickupAt),
		Reason: m.ReasonText(), Answer: moveAnswers[m.Answer],
	}
	if m.RespondBy != nil {
		out.RespondBy = timestamppb.New(*m.RespondBy)
	}
	if m.AnsweredAt != nil {
		out.AnsweredAt = timestamppb.New(*m.AnsweredAt)
	}
	return out
}

// GetRescheduleMessages implements ordersv1connect.OrderAdminServiceHandler.
func (h *AdminHandler) GetRescheduleMessages(ctx context.Context, req *connect.Request[ordersv1.GetRescheduleMessagesRequest]) (*connect.Response[ordersv1.GetRescheduleMessagesResponse], error) {
	list, err := h.admin.MoveMessages(ctx, req.Msg.GetCodes())
	if err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	out := make([]*ordersv1.RescheduleMessage, len(list))
	for i, m := range list {
		out[i] = &ordersv1.RescheduleMessage{
			Code: m.Code, CustomerName: m.CustomerName, CustomerPhone: m.CustomerPhone,
			Text: m.Text, WhatsappUrl: m.WhatsAppURL, RespondBy: timestamppb.New(m.RespondBy),
		}
	}
	return connect.NewResponse(&ordersv1.GetRescheduleMessagesResponse{Messages: out}), nil
}
