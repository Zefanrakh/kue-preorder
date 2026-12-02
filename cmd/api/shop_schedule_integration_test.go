//go:build integration

package main

import (
	"context"
	"net/http"
	"testing"

	"connectrpc.com/connect"

	ordersv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/orders/v1"
	schedulingv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/scheduling/v1"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/scheduling/v1/schedulingv1connect"
)

// The storefront's calendar through the real wiring, without signing in: a
// confirmed order's batch closes its day once its shopping cutoff is near,
// and a CDN may keep the answer for a minute.
func TestShopSchedule_FollowsConfirmedOrders(t *testing.T) {
	w := newWired(t)
	ctx := t.Context()
	placed, _ := w.placed(t, 8) // 20 donuts for Thursday 09.00: made from 07.30, shopped for by Wednesday 19.30
	owner, _ := w.staff(t, "owner")
	_, err := owner.RecordManualPayment(ctx, connect.NewRequest(&ordersv1.RecordManualPaymentRequest{
		Code: placed.GetCode(), AmountIdr: 80000, Reference: "BCA 1", Note: "DP",
	}))
	noErr(t, err)
	var header http.Header
	capture := connect.WithInterceptors(connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			res, err := next(ctx, req)
			if res != nil {
				header = res.Header()
			}
			return res, err
		}
	}))
	shop := schedulingv1connect.NewShopScheduleServiceClient(w.http, w.url, connect.WithHTTPGet(), capture)
	schedule := func() *schedulingv1.GetShopScheduleResponse {
		t.Helper()
		res, err := shop.GetShopSchedule(ctx, connect.NewRequest(&schedulingv1.GetShopScheduleRequest{FromDate: "2026-10-08", ToDate: "2026-10-09"}))
		noErr(t, err)
		return res.Msg
	}

	monday := schedule()
	if days := monday.GetUnavailableDays(); len(days) != 0 {
		t.Errorf("Monday: unavailable %v, want Thursday and Friday open", days)
	}
	if monday.GetPickupWindowStart() != "09:00" || monday.GetPickupWindowEnd() != "17:00" || monday.GetToday() != "2026-10-05" {
		t.Errorf("Monday: %v, want the default pickup hours and today the 5th", monday)
	}
	if got := header.Get("Cache-Control"); got != "public, max-age=60" {
		t.Errorf("Cache-Control = %q, want public for a minute", got)
	}

	w.clock.Set(wib(7, 19, 10)) // 20 minutes before the batch's shopping closes
	got := schedule()

	// Friday has no batch: a 17.00 pickup is still shopped for by 04.59.
	if days := got.GetUnavailableDays(); got.GetToday() != "2026-10-07" || len(days) != 1 || days[0].GetDate() != "2026-10-08" ||
		days[0].GetReason() != schedulingv1.UnavailableReason_UNAVAILABLE_REASON_ORDERS_CLOSED {
		t.Errorf("Wednesday 19.10: today %s, unavailable %v; want Thursday closed with its batch", got.GetToday(), days)
	}
}
