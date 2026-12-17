//go:build integration

package main

import (
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	ordersv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/orders/v1"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/orders/v1/ordersv1connect"
)

func shift(days int32) *ordersv1.RescheduleMove {
	return &ordersv1.RescheduleMove{To: &ordersv1.RescheduleMove_ShiftDays{ShiftDays: days}}
}

func toDate(date string) *ordersv1.RescheduleMove {
	return &ordersv1.RescheduleMove{To: &ordersv1.RescheduleMove_NewDate{NewDate: date}}
}

// confirmed places an order for day with its DP of 80,000 paid.
func (w *wired) confirmed(t *testing.T, owner ordersv1connect.OrderAdminServiceClient, day int32) *ordersv1.Order {
	t.Helper()
	o, _ := w.placed(t, day)
	res, err := owner.RecordManualPayment(t.Context(), connect.NewRequest(&ordersv1.RecordManualPaymentRequest{
		Code: o.GetCode(), AmountIdr: 80000, Reference: "BCA 1", Note: "DP",
	}))
	noErr(t, err)
	return res.Msg.GetOrder()
}

// The owner previews a move, sees why one order cannot go there, and moves
// the other: over HTTP, through every real repository. The customer then
// sees the new pickup time.
func TestReschedule_PreviewThenMove(t *testing.T) {
	w := newWired(t)
	ctx := t.Context()
	owner, _ := w.staff(t, "owner")
	thursday, friday := w.confirmed(t, owner, 8), w.confirmed(t, owner, 9)
	_, err := w.d.Pool().Exec(ctx, "insert into closed_dates (tenant_id, date, reason, created_at) select tenant_id, '2026-10-11', 'Acara keluarga', now() from closed_dates limit 1")
	noErr(t, err)

	res, err := owner.PreviewReschedule(ctx, connect.NewRequest(&ordersv1.PreviewRescheduleRequest{
		Codes: []string{friday.GetCode(), thursday.GetCode()}, Move: shift(2),
	}))
	noErr(t, err)
	p := res.Msg
	if len(p.GetOrders()) != 2 || p.GetOrders()[0].GetCode() != thursday.GetCode() || p.GetOrders()[0].GetProblem() != nil ||
		!p.GetOrders()[0].GetNewPickupAt().AsTime().Equal(wib(10, 9, 0)) || p.GetOrders()[0].GetNewProductionDate() != "2026-10-10" || p.GetOrders()[0].GetPaidIdr() != 80000 {
		t.Errorf("preview = %v, want Thursday's order on Saturday first", p.GetOrders())
	}
	if pr := p.GetOrders()[1].GetProblem(); pr.GetReason() != "closed" || pr.GetMessage() == "" {
		t.Errorf("Friday's order to a closed Sunday: problem = %v, want closed", pr)
	}
	if len(p.GetBatches()) != 2 || p.GetBatches()[0].GetDate() != "2026-10-08" || p.GetBatches()[0].GetLeaving() != 1 || p.GetBatches()[1].GetJoining() != 1 ||
		p.GetCustomers() != 1 || p.GetPaidIdr() != 80000 {
		t.Errorf("preview totals = %v", p)
	}

	item := func(o *ordersv1.Order) *ordersv1.RescheduleItem {
		return &ordersv1.RescheduleItem{Code: o.GetCode(), PickupAt: o.GetSchedule().GetPickupAt()}
	}
	req := &ordersv1.RescheduleOrdersRequest{
		IdempotencyKey: uuid.NewString(), Orders: []*ordersv1.RescheduleItem{item(thursday), item(friday)}, Move: shift(2),
		Reason: ordersv1.RescheduleReason_RESCHEDULE_REASON_ILLNESS,
	}
	if _, err := owner.RescheduleOrders(ctx, connect.NewRequest(req)); precondition(t, err) != "cannot_reschedule" {
		t.Errorf("moving both: error = %v", err)
	}
	req.Orders = req.GetOrders()[:1]
	moved, err := owner.RescheduleOrders(ctx, connect.NewRequest(req)) // the refused try did not use up the key
	noErr(t, err)
	if o := moved.Msg.GetOrders(); len(o) != 1 || o[0].GetCode() != thursday.GetCode() || !o[0].GetNewPickupAt().AsTime().Equal(wib(10, 9, 0)) {
		t.Errorf("moved = %v", o)
	}
	got, err := owner.GetOrder(ctx, connect.NewRequest(&ordersv1.GetOrderRequest{Code: thursday.GetCode()}))
	noErr(t, err)
	if o := got.Msg.GetOrder(); !o.GetSchedule().GetPickupAt().AsTime().Equal(wib(10, 9, 0)) || !o.GetSchedule().GetBalanceDueAt().AsTime().Equal(wib(9, 19, 30)) {
		t.Errorf("order = pickup %v, balance due %v", o.GetSchedule().GetPickupAt().AsTime(), o.GetSchedule().GetBalanceDueAt().AsTime())
	}

	kitchen, _ := w.staff(t, "kitchen")
	if _, err := kitchen.PreviewReschedule(ctx, connect.NewRequest(&ordersv1.PreviewRescheduleRequest{Codes: []string{friday.GetCode()}, Move: shift(1)})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("kitchen preview: code = %v, want PermissionDenied", connect.CodeOf(err))
	}
	if _, err := kitchen.RescheduleOrders(ctx, connect.NewRequest(req)); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("kitchen move: code = %v, want PermissionDenied", connect.CodeOf(err))
	}
	for name, bad := range map[string]*ordersv1.RescheduleOrdersRequest{
		"idempotency_key": {IdempotencyKey: "x", Orders: req.GetOrders(), Move: shift(1), Reason: req.GetReason()},
		"move":            {IdempotencyKey: uuid.NewString(), Orders: req.GetOrders(), Move: toDate("besok"), Reason: req.GetReason()},
		"reason":          {IdempotencyKey: uuid.NewString(), Orders: req.GetOrders(), Move: shift(1)},
		"orders": {IdempotencyKey: uuid.NewString(), Move: shift(1), Reason: req.GetReason(), Orders: []*ordersv1.RescheduleItem{
			{Code: friday.GetCode(), PickupAt: &timestamppb.Timestamp{Seconds: 1 << 50}}, // no such year
		}},
	} {
		if _, err := owner.RescheduleOrders(ctx, connect.NewRequest(bad)); connect.CodeOf(err) != connect.CodeInvalidArgument || fieldError(err, name) == "" {
			t.Errorf("bad %s: error = %v", name, err)
		}
	}
}

// moves counts what moving orders left in the database.
func (w *wired) moves(t *testing.T) (requests, orders, audits, events int) {
	t.Helper()
	noErr(t, w.d.Pool().QueryRow(t.Context(), `select (select count(*) from reschedule_requests), (select count(*) from order_reschedules),
		(select count(*) from audit_log where action = 'orders.order.rescheduled'), (select count(*) from outbox where event_type = 'order.rescheduled')`).
		Scan(&requests, &orders, &audits, &events))
	return requests, orders, audits, events
}

// While another transaction holds the order, every copy of a request waits;
// let go, one moves the order and the others answer what it did.
func TestReschedule_RetriesAtOnceMoveOnce(t *testing.T) {
	w := newWired(t)
	ctx := t.Context()
	owner, _ := w.staff(t, "owner")
	o := w.confirmed(t, owner, 8)
	req := func(key string) *ordersv1.RescheduleOrdersRequest {
		return &ordersv1.RescheduleOrdersRequest{
			IdempotencyKey: key, Orders: []*ordersv1.RescheduleItem{{Code: o.GetCode(), PickupAt: o.GetSchedule().GetPickupAt()}}, Move: shift(2),
			Reason: ordersv1.RescheduleReason_RESCHEDULE_REASON_SHOP_CLOSED,
		}
	}
	atOnce := func(keys ...string) []error {
		hold, err := w.d.Pool().Begin(ctx)
		noErr(t, err)
		defer func() { _ = hold.Rollback(ctx) }()
		_, err = hold.Exec(ctx, "select 1 from orders where code = $1 for update", o.GetCode())
		noErr(t, err)
		errs := make([]error, len(keys))
		var wg sync.WaitGroup
		for i, k := range keys {
			wg.Go(func() { _, errs[i] = owner.RescheduleOrders(ctx, connect.NewRequest(req(k))) })
		}
		// Asked on the connection that holds the order: the waiting requests
		// may have all the others.
		for waiting, tries := 0, 0; waiting < len(keys); tries++ {
			if tries == 200 {
				t.Fatalf("%d of %d requests wait for a lock", waiting, len(keys))
			}
			time.Sleep(25 * time.Millisecond)
			noErr(t, hold.QueryRow(ctx, "select count(distinct pid) from pg_locks where not granted").Scan(&waiting))
		}
		noErr(t, hold.Rollback(ctx))
		wg.Wait()
		return errs
	}

	key := uuid.NewString()
	for i, err := range atOnce(key, key, key) {
		if err != nil {
			t.Errorf("copy %d: error = %v", i, err)
		}
	}
	if r, n, a, e := w.moves(t); r != 1 || n != 1 || a != 1 || e != 1 {
		t.Errorf("%d requests, %d moves, %d audits, %d events; want one of each", r, n, a, e)
	}

	// Two people, each with their own key, who both saw Saturday.
	o.Schedule.PickupAt = timestamppb.New(wib(10, 9, 0))
	errs := atOnce(uuid.NewString(), uuid.NewString())
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("errors = %v, want one to move it and one refused", errs)
	}
	for _, err := range errs {
		if err != nil && precondition(t, err) != "order_changed" {
			t.Errorf("the second: error = %v, want order_changed", err)
		}
	}
	if r, n, a, e := w.moves(t); r != 2 || n != 2 || a != 2 || e != 2 {
		t.Errorf("%d requests, %d moves, %d audits, %d events; want two of each", r, n, a, e)
	}
}
