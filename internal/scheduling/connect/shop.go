package connect

import (
	"context"
	"log/slog"

	"connectrpc.com/connect"

	schedulingv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/scheduling/v1"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/scheduling/v1/schedulingv1connect"
	"github.com/Zefanrakh/kue-preorder/internal/platform/rpcerr"
	"github.com/Zefanrakh/kue-preorder/internal/scheduling"
)

// ShopHandler serves kuepreorder.scheduling.v1.ShopScheduleService, the
// storefront's public calendar.
type ShopHandler struct {
	shop   *scheduling.Shop
	logger *slog.Logger
}

var _ schedulingv1connect.ShopScheduleServiceHandler = (*ShopHandler)(nil)

// NewShopHandler returns a handler backed by shop.
func NewShopHandler(shop *scheduling.Shop, logger *slog.Logger) *ShopHandler {
	return &ShopHandler{shop: shop, logger: logger}
}

var unavailableReasons = map[scheduling.UnavailableReason]schedulingv1.UnavailableReason{
	scheduling.UnavailableClosed:       schedulingv1.UnavailableReason_UNAVAILABLE_REASON_CLOSED,
	scheduling.UnavailableOrdersClosed: schedulingv1.UnavailableReason_UNAVAILABLE_REASON_ORDERS_CLOSED,
	scheduling.UnavailableTooFar:       schedulingv1.UnavailableReason_UNAVAILABLE_REASON_TOO_FAR,
}

// GetShopSchedule implements schedulingv1connect.ShopScheduleServiceHandler.
func (h *ShopHandler) GetShopSchedule(ctx context.Context, req *connect.Request[schedulingv1.GetShopScheduleRequest]) (*connect.Response[schedulingv1.GetShopScheduleResponse], error) {
	var p parser
	from, to := p.date("from_date", req.Msg.GetFromDate()), p.date("to_date", req.Msg.GetToDate())
	if err := p.err(); err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	s, err := h.shop.Schedule(ctx, from, to)
	if err != nil {
		return nil, rpcerr.Wrap(ctx, h.logger, err, nil)
	}
	out := &schedulingv1.GetShopScheduleResponse{
		PickupWindowStart: s.PickupStart.String(), PickupWindowEnd: s.PickupEnd.String(), Today: s.Today.String(),
	}
	for _, u := range s.Unavailable {
		out.UnavailableDays = append(out.UnavailableDays, &schedulingv1.UnavailableDay{
			Date: u.Date.String(), Reason: unavailableReasons[u.Reason], Label: u.Label,
		})
	}
	return connect.NewResponse(out), nil
}
