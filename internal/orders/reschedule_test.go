package orders_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"pgregory.net/rapid"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/orders"
	"github.com/Zefanrakh/kue-preorder/internal/payments"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
)

// later asks for list to move by days, as the owner saw them.
func (o *office) later(days int32, list ...orders.Order) orders.RescheduleRequest {
	req := orders.RescheduleRequest{IdempotencyKey: uuid.New(), Move: orders.Move{ShiftDays: days}, Reason: orders.RescheduleShopClosed}
	for _, x := range list {
		req.Items = append(req.Items, orders.RescheduleItem{Code: x.Code, PickupAt: x.PickupAt})
	}
	return req
}

// also places another order for the office's customer, with its DP paid.
func (o *office) also(t *testing.T, pickup time.Time) orders.Order {
	t.Helper()
	p := o.place(t, o.placeRequest(pickup, line(o.chocolate, 10)))
	got, err := o.admin.RecordPayment(t.Context(), p.Code, orders.ManualPayment{AmountIDR: p.DPRequiredIDR, Reference: "BCA 2", Note: "DP"})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (o *office) reschedule(t *testing.T, req orders.RescheduleRequest) []orders.RescheduledOrder {
	t.Helper()
	got, err := o.admin.Reschedule(t.Context(), req)
	if err != nil {
		t.Fatalf("Reschedule() error = %v", err)
	}
	return got
}

func to(d clock.Date) orders.Move { return orders.Move{NewDate: &d} }

// Wednesday's order, its DP paid, moves two days: everything but the DP
// deadline follows, the balance deadline by the distance checkout locked.
func TestReschedule_MovesTheSchedule(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	before := o.pay(t, 49500)
	o.policies.policy.BalanceDueHoursBefore = 48 // since checkout; this order keeps its 12
	o.repo.events, o.repo.audits = nil, nil

	moved := o.reschedule(t, o.later(2, before))

	if len(moved) != 1 || moved[0].Code != before.Code || !moved[0].OldPickupAt.Equal(wib(7, 9, 0)) || !moved[0].NewPickupAt.Equal(wib(9, 9, 0)) ||
		moved[0].OldProductionDate != date(7) || moved[0].NewProductionDate != date(9) || moved[0].PaidIDR != 49500 || moved[0].Problem != nil {
		t.Errorf("Reschedule() = %+v", moved)
	}
	after := o.current(t)
	if !after.PickupAt.Equal(wib(9, 9, 0)) || !after.ProductionStart.Equal(wib(9, 7, 30)) || after.ProductionDate != date(9) ||
		!after.ShoppingCutoffAt.Equal(wib(8, 19, 30)) || !after.BalanceDueAt.Equal(wib(8, 19, 30)) {
		t.Errorf("schedule = pickup %v, production %v on %v, cutoff %v, balance %v", after.PickupAt, after.ProductionStart, after.ProductionDate, after.ShoppingCutoffAt, after.BalanceDueAt)
	}
	if !after.DPDueAt.Equal(before.DPDueAt) || after.Status != orders.Confirmed || after.Payment != payments.DPPaid {
		t.Errorf("the move changed more than the schedule: %+v", after)
	}

	e := o.lastEvent()
	if o.repo.eventTypes()[0] != "order.rescheduled" || len(o.repo.events) != 1 || e["production_date"] != "2026-10-09" ||
		e["from_production_date"] != "2026-10-07" || e["counts_for_production"] != true {
		t.Errorf("events = %v, %v", o.repo.eventTypes(), e)
	}
	if len(o.repo.audits) != 1 {
		t.Fatalf("%d audit entries, want one", len(o.repo.audits))
	}
	a := o.repo.audits[0]
	if a.Action != "orders.order.rescheduled" || a.Reason != "toko libur" || a.EntityID != before.ID || a.ActorID != o.staff.user {
		t.Errorf("audit = %+v", a)
	}
}

// All to one date, in the owner's words; each keeps its time of day.
func TestReschedule_ToOneDate(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	wednesday, thursday := o.pay(t, 49500), o.also(t, wib(8, 14, 15))
	o.repo.audits = nil
	req := o.later(0, thursday, wednesday)
	req.Move, req.Reason, req.Text = to(date(12)), orders.RescheduleOther, "  Oven kami diganti  "

	moved := o.reschedule(t, req)

	if len(moved) != 2 || moved[0].Code != wednesday.Code || !moved[0].NewPickupAt.Equal(wib(12, 9, 0)) || !moved[1].NewPickupAt.Equal(wib(12, 14, 15)) {
		t.Errorf("Reschedule() = %+v, want both on the 12th at their own time, by old pickup", moved)
	}
	if len(o.repo.audits) != 2 || o.repo.audits[0].Reason != "Oven kami diganti" {
		t.Errorf("audits = %+v", o.repo.audits)
	}
	if len(o.repo.without) != 2 {
		t.Errorf("batch cutoffs left out %v, want the two orders that leave", o.repo.without)
	}
}

// The open balance invoice closes at the old deadline: it ends, and the
// worker bills the same balance until the new one. A DP still awaited keeps
// its invoice and its deadline.
func TestReschedule_Invoices(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	o.pay(t, 49500)
	if err := o.auto.EnsureBalanceInvoice(t.Context(), tenant, o.order.ID); err != nil {
		t.Fatal(err)
	}
	waiting := o.place(t, o.placeRequest(wib(8, 10, 0), line(o.chocolate, 10)))

	o.reschedule(t, o.later(3, o.current(t), waiting))
	if err := o.auto.EnsureBalanceInvoice(t.Context(), tenant, o.order.ID); err != nil {
		t.Fatal(err)
	}

	bs := balances(o.current(t).Payments)
	if len(bs) != 2 || bs[0].State != payments.StateExpired || bs[1].State != payments.StatePending || bs[1].AmountIDR != 49500 ||
		!bs[1].ExpiresAt.Equal(wib(9, 19, 30)) {
		t.Errorf("balance invoices = %+v, want the old one ended and a new one until Friday 19.30", bs)
	}
	got, err := o.admin.Get(t.Context(), waiting.Code)
	if err != nil || !got.PickupAt.Equal(wib(11, 10, 0)) || !got.DPDueAt.Equal(waiting.DPDueAt) || got.Payments[0].State != payments.StatePending {
		t.Errorf("order waiting for its DP = %+v, %v; want it moved with its DP invoice open", got, err)
	}
	counts := map[any]any{}
	for _, e := range o.repo.events {
		if e.Type == "order.rescheduled" {
			p := e.Payload.(map[string]any)
			counts[p["code"]] = p["counts_for_production"]
		}
	}
	if counts[waiting.Code] != false || counts[o.order.Code] != true || len(counts) != 2 {
		t.Errorf("counts for production = %v, want only the order with its DP in", counts)
	}
}

// What cannot move says why, in the preview and when asked anyway; then
// nothing moves, not even the orders that could.
func TestReschedule_Problems(t *testing.T) {
	far := clock.Date{Year: 2027, Month: time.October, Day: 20}
	tests := map[string]struct {
		prepare func(t *testing.T, o *office)
		move    orders.Move
		want    string
	}{
		"in production": {func(t *testing.T, o *office) { o.pay(t, 99000); o.advance(t, orders.InProduction) }, orders.Move{ShiftDays: 2}, "not_movable"},
		"ended": {func(_ *testing.T, o *office) {
			o.clock.Set(wib(5, 14, 0))
			_, _ = o.auto.ExpireUnpaid(t.Context(), tenant)
		}, orders.Move{ShiftDays: 2}, "not_movable"},
		"same day": {nil, to(date(7)), "not_later"},
		"earlier":  {nil, to(date(6)), "not_later"},
		"closed": {func(_ *testing.T, o *office) {
			o.schedules.closed = map[clock.Date]string{date(9): "Pulang kampung"}
		}, orders.Move{ShiftDays: 2}, "closed"},
		"shopping closed": {func(_ *testing.T, o *office) {
			o.repo.cutoffs = map[clock.Date]time.Time{date(9): monday10.Add(20 * time.Minute)}
		}, orders.Move{ShiftDays: 2}, "cutoff_passed"},
		"shopping closes before its DP is due": {func(_ *testing.T, o *office) {
			o.repo.cutoffs = map[clock.Date]time.Time{date(9): monday10.Add(2 * time.Hour)}
		}, orders.Move{ShiftDays: 2}, "cutoff_passed"},
		"new pickup hours": {func(_ *testing.T, o *office) { o.schedules.settings.PickupStart = 10 * 60 }, orders.Move{ShiftDays: 2}, "outside_window"},
		"too far":          {nil, to(far), "too_far"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			o := newOffice(t, identity.RoleOwner)
			other := o.also(t, wib(6, 12, 0))
			if tt.prepare != nil {
				tt.prepare(t, o)
			}
			p, a, e := o.written()

			got, err := o.admin.PreviewReschedule(t.Context(), []string{o.order.Code}, tt.move)
			if err != nil || len(got.Orders) != 1 || got.Orders[0].Problem == nil || got.Orders[0].Problem.Reason != tt.want || got.Orders[0].Problem.Message == "" {
				t.Fatalf("PreviewReschedule() = %+v, %v; want problem %s", got, err, tt.want)
			}
			if len(got.Batches) != 0 || got.Customers != 0 || got.PaidIDR != 0 {
				t.Errorf("preview counts an order that cannot move: %+v", got)
			}
			req := o.later(0, o.order, other)
			req.Move = tt.move
			_, err = o.admin.Reschedule(t.Context(), req)
			if precondition(err) != "cannot_reschedule" || !strings.Contains(err.Error(), o.order.Code) {
				t.Errorf("Reschedule() error = %v, want cannot_reschedule naming %s", err, o.order.Code)
			}
			if p2, a2, e2 := o.written(); p2 != p || a2 != a || e2 != e || !o.current(t).PickupAt.Equal(wib(7, 9, 0)) {
				t.Error("a refused move wrote something")
			}
			if o.repo.moved != nil {
				t.Errorf("a refused move moved %v", o.repo.moved)
			}
		})
	}
}

// The preview counts the batches orders in production leave and join, the
// customers, and what they paid; it stores nothing. An order still waiting
// for its DP is in no batch.
func TestPreviewReschedule(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	first := o.pay(t, 49500)
	second, third := o.also(t, wib(7, 11, 0)), o.also(t, wib(8, 9, 0))
	waiting := o.place(t, o.placeRequest(wib(8, 10, 0), line(o.chocolate, 10)))
	p, a, e := o.written()

	got, err := o.admin.PreviewReschedule(t.Context(), []string{waiting.Code, " " + strings.ToLower(third.Code), second.Code, first.Code}, orders.Move{ShiftDays: 1})

	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, m := range got.Orders {
		codes = append(codes, m.Code)
	}
	if want := []string{first.Code, second.Code, third.Code, waiting.Code}; !slices.Equal(codes, want) {
		t.Errorf("orders = %v, want %v by pickup", codes, want)
	}
	want := []orders.BatchChange{{Date: date(7), Leaving: 2}, {Date: date(8), Leaving: 1, Joining: 2}, {Date: date(9), Joining: 1}}
	if !slices.Equal(got.Batches, want) {
		t.Errorf("batches = %+v, want %+v", got.Batches, want)
	}
	if got.Customers != 1 || got.PaidIDR != 49500+second.DPRequiredIDR+third.DPRequiredIDR {
		t.Errorf("%d customers, %d paid", got.Customers, got.PaidIDR)
	}
	if p2, a2, e2 := o.written(); p2 != p || a2 != a || e2 != e || len(o.repo.moves) != 0 {
		t.Error("a preview wrote something")
	}
}

// The preview asks what the batches orders in production leave count on
// that may not last, each batch with the day it moves to, and passes the
// warnings on as they are. An order still waiting for its DP leaves no
// batch, nor does one that cannot move; with no batch left, nothing is
// asked.
func TestPreviewReschedule_Perishables(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	first := o.pay(t, 49500)
	second, third, stuck := o.also(t, wib(7, 11, 0)), o.also(t, wib(8, 9, 0)), o.also(t, wib(9, 9, 0))
	waiting := o.place(t, o.placeRequest(wib(6, 12, 0), line(o.chocolate, 10)))
	o.schedules.closed = map[clock.Date]string{date(10): "Libur"}
	stops := wib(8, 10, 0)
	risks := []orders.PerishableRisk{
		{BatchDate: date(7), NewProductionDate: date(8), Name: "Butter", Qty: 450, Reason: orders.PerishableExpires, StopsAt: &stops},
		{BatchDate: date(8), NewProductionDate: date(9), Name: "Krim segar", Qty: 100, Reason: orders.PerishableOrdered},
	}
	o.perishables.risks = risks

	got, err := o.admin.PreviewReschedule(t.Context(), []string{stuck.Code, waiting.Code, third.Code, second.Code, first.Code}, orders.Move{ShiftDays: 1})

	if err != nil {
		t.Fatal(err)
	}
	want := []orders.BatchMove{{From: date(7), To: date(8)}, {From: date(8), To: date(9)}}
	if len(o.perishables.asked) != 1 || !slices.Equal(o.perishables.asked[0], want) {
		t.Errorf("asked about %v, want %v", o.perishables.asked, want)
	}
	if fmt.Sprint(got.Perishables) != fmt.Sprint(risks) {
		t.Errorf("perishables = %+v, want %+v", got.Perishables, risks)
	}

	alone, err := o.admin.PreviewReschedule(t.Context(), []string{waiting.Code, stuck.Code}, orders.Move{ShiftDays: 1})
	if err != nil || alone.Perishables == nil || len(alone.Perishables) != 0 || len(o.perishables.asked) != 1 {
		t.Errorf("nothing in production leaves: perishables %v, %v; asked %d times", alone.Perishables, err, len(o.perishables.asked))
	}

	o.perishables.err = errors.New("connection reset")
	if _, err := o.admin.PreviewReschedule(t.Context(), []string{first.Code}, orders.Move{ShiftDays: 1}); !errors.Is(err, o.perishables.err) {
		t.Errorf("stock unreadable: error = %v", err)
	}
}

// A request sent twice moves once and answers the same, whatever order the
// client lists its orders in; the key is not good for another request.
func TestReschedule_SentTwice(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	first, second := o.pay(t, 49500), o.also(t, wib(8, 9, 0))
	req := o.later(2, first, second)
	once := o.reschedule(t, req)
	p, a, e := o.written()

	again := req
	again.Items = []orders.RescheduleItem{req.Items[1], req.Items[0]}
	if got := o.reschedule(t, again); fmt.Sprint(got) != fmt.Sprint(once) {
		t.Errorf("sent twice = %+v, want %+v", got, once)
	}
	if !o.current(t).PickupAt.Equal(wib(9, 9, 0)) {
		t.Errorf("pickup = %v, want it moved once", o.current(t).PickupAt)
	}
	other := req
	other.Move = orders.Move{ShiftDays: 3}
	if _, err := o.admin.Reschedule(t.Context(), other); precondition(err) != "idempotency_key_reused" {
		t.Errorf("the key for another move: error = %v", err)
	}
	if p2, a2, e2 := o.written(); p2 != p || a2 != a || e2 != e {
		t.Error("a repeated request wrote something")
	}
}

// Two people who both looked at Wednesday's order move it once, not twice.
func TestReschedule_OrderChanged(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	seen := o.pay(t, 49500)
	o.reschedule(t, o.later(2, seen))

	if _, err := o.admin.Reschedule(t.Context(), o.later(2, seen)); precondition(err) != "order_changed" {
		t.Errorf("error = %v, want order_changed", err)
	}
	if !o.current(t).PickupAt.Equal(wib(9, 9, 0)) {
		t.Errorf("pickup = %v, want Friday", o.current(t).PickupAt)
	}
}

func TestReschedule_RefusesBadRequests(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	ok := o.later(2, o.order)
	d := date(9)
	tests := map[string]struct {
		change func(r *orders.RescheduleRequest)
		field  string
	}{
		"no key":         {func(r *orders.RescheduleRequest) { r.IdempotencyKey = uuid.Nil }, "idempotency_key"},
		"no orders":      {func(r *orders.RescheduleRequest) { r.Items = nil }, "orders"},
		"too many":       {func(r *orders.RescheduleRequest) { r.Items = make([]orders.RescheduleItem, 101) }, "orders"},
		"no pickup time": {func(r *orders.RescheduleRequest) { r.Items = []orders.RescheduleItem{{Code: o.order.Code}} }, "orders"},
		"twice":          {func(r *orders.RescheduleRequest) { r.Items = append(r.Items, r.Items[0]) }, "orders"},
		"malformed code": {func(r *orders.RescheduleRequest) { r.Items = []orders.RescheduleItem{{Code: "K7", PickupAt: monday10}} }, "orders"},
		"unknown code": {func(r *orders.RescheduleRequest) {
			r.Items = []orders.RescheduleItem{{Code: "AAAAAA", PickupAt: monday10}}
		}, "orders"},
		"no move":         {func(r *orders.RescheduleRequest) { r.Move = orders.Move{} }, "move"},
		"61 days":         {func(r *orders.RescheduleRequest) { r.Move.ShiftDays = 61 }, "move"},
		"backwards":       {func(r *orders.RescheduleRequest) { r.Move.ShiftDays = -1 }, "move"},
		"days and a date": {func(r *orders.RescheduleRequest) { r.Move.NewDate = &d }, "move"},
		"no reason":       {func(r *orders.RescheduleRequest) { r.Reason = "" }, "reason"},
		"other, unsaid":   {func(r *orders.RescheduleRequest) { r.Reason, r.Text = orders.RescheduleOther, "  " }, "reason_text"},
		"long words":      {func(r *orders.RescheduleRequest) { r.Text = strings.Repeat("a", 301) }, "reason_text"},
		"two lines":       {func(r *orders.RescheduleRequest) { r.Text = "oven rusak\nmaaf" }, "reason_text"},
		"wide spaces":     {func(r *orders.RescheduleRequest) { r.Text = "oven     rusak" }, "reason_text"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			req := ok
			req.Items = slices.Clone(ok.Items)
			tt.change(&req)
			if _, err := o.admin.Reschedule(t.Context(), req); fieldError(err, tt.field) == "" {
				t.Errorf("error = %v, want a field error on %s", err, tt.field)
			}
		})
	}
	if _, err := o.admin.PreviewReschedule(t.Context(), nil, orders.Move{ShiftDays: 1}); fieldError(err, "codes") == "" {
		t.Errorf("preview of nothing: error = %v", err)
	}
	if _, err := o.admin.PreviewReschedule(t.Context(), []string{"AAAAAA"}, orders.Move{ShiftDays: 1}); fieldError(err, "codes") == "" {
		t.Errorf("preview of an unknown order: error = %v", err)
	}
}

// Wherever an order moves, its schedule stays one that checkout could have
// locked (§15): later than before, at the same time of day, on an open day,
// with the shopping before the production before the pickup, and the balance
// due as long before production as it was. So no move ever makes a balance
// overdue.
func TestReschedule_Invariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		o := newOffice(t, identity.RoleOwner)
		o.schedules.settings.ShoppingBufferHours = rapid.Int32Range(0, 48).Draw(rt, "shopping buffer")
		o.schedules.closed = map[clock.Date]string{}
		for _, d := range rapid.SliceOfN(rapid.IntRange(6, 31), 0, 8).Draw(rt, "closed") {
			o.schedules.closed[date(d)] = "Libur"
		}
		before := o.order
		if rapid.Bool().Draw(rt, "paid") {
			before = o.pay(t, 49500)
		}
		o.clock.Advance(time.Duration(rapid.IntRange(0, 48*60).Draw(rt, "minutes later")) * time.Minute)
		req := o.later(rapid.Int32Range(1, 20).Draw(rt, "days"), before)
		if rapid.Bool().Draw(rt, "to a date") {
			req.Move = to(date(rapid.IntRange(1, 31).Draw(rt, "date")))
		}

		_, err := o.admin.Reschedule(t.Context(), req)

		after := o.current(t)
		if err != nil {
			if precondition(err) != "cannot_reschedule" {
				rt.Fatalf("error = %v", err)
			}
			if !after.PickupAt.Equal(before.PickupAt) {
				rt.Fatal("a refused move moved the order")
			}
			return
		}
		shift := after.PickupAt.Sub(before.PickupAt)
		if shift < 24*time.Hour || shift%(24*time.Hour) != 0 {
			rt.Fatalf("moved by %v, want whole days later", shift)
		}
		if after.ProductionStart.Sub(before.ProductionStart) != shift || after.BalanceDueAt.Sub(before.BalanceDueAt) != shift {
			rt.Fatalf("production moved %v and the balance %v, want %v", after.ProductionStart.Sub(before.ProductionStart), after.BalanceDueAt.Sub(before.BalanceDueAt), shift)
		}
		if after.ProductionDate != clock.DateOf(after.ProductionStart) {
			rt.Fatalf("production date %v for %v", after.ProductionDate, after.ProductionStart)
		}
		if after.ShoppingCutoffAt.After(after.ProductionStart) || after.ProductionStart.After(after.PickupAt) || !after.ShoppingCutoffAt.After(o.clock.Now()) {
			rt.Fatalf("cutoff %v, production %v, pickup %v", after.ShoppingCutoffAt, after.ProductionStart, after.PickupAt)
		}
		for _, d := range []clock.Date{clock.DateOf(after.PickupAt), after.ProductionDate} {
			if o.schedules.closed[d] != "" {
				rt.Fatalf("moved to %v, a closed day", d)
			}
		}
	})
}

// Everything one day later, after the shopping for tomorrow is done: the
// orders that leave a day do not hold its cutoff. One that cannot leave does,
// and then nobody joins it, in the preview as when asked.
func TestReschedule_OneDayLater(t *testing.T) {
	setup := func(t *testing.T) (o *office, wednesday, thursday orders.Order) {
		o = newOffice(t, identity.RoleOwner)
		wednesday = o.pay(t, 49500)
		thursday = o.also(t, wib(8, 9, 0))
		early := o.repo.orders[thursday.ID]
		early.ShoppingCutoffAt = monday10.Add(-time.Hour) // another order of that day was made early
		o.repo.orders[thursday.ID] = early
		o.repo.holds = map[uuid.UUID]bool{wednesday.ID: true, thursday.ID: true}
		return o, wednesday, thursday
	}

	t.Run("all leave", func(t *testing.T) {
		o, wednesday, thursday := setup(t)
		moved := o.reschedule(t, o.later(1, wednesday, thursday))
		if moved[0].NewProductionDate != date(8) || moved[1].NewProductionDate != date(9) {
			t.Errorf("moved = %+v", moved)
		}
	})
	t.Run("one stays", func(t *testing.T) {
		o, wednesday, thursday := setup(t)
		o.schedules.closed = map[clock.Date]string{date(9): "Libur"}
		got, err := o.admin.PreviewReschedule(t.Context(), []string{wednesday.Code, thursday.Code}, orders.Move{ShiftDays: 1})
		if err != nil {
			t.Fatal(err)
		}
		if p := got.Orders[1].Problem; p == nil || p.Reason != "closed" {
			t.Errorf("Thursday's order: problem = %+v, want closed", p)
		}
		if p := got.Orders[0].Problem; p == nil || p.Reason != "cutoff_passed" {
			t.Errorf("Wednesday's order: problem = %+v, want cutoff_passed: Thursday's stays and its shopping is done", p)
		}
	})
}

// An order overdue for days, with nothing to end it, would still be overdue
// a day later and lose its DP for it. Paid in full, it has nothing due.
func TestReschedule_BalanceStillOverdue(t *testing.T) {
	for name, tt := range map[string]struct {
		paid int64
		want string
	}{"DP only": {49500, "balance_overdue"}, "paid in full": {99000, ""}} {
		t.Run(name, func(t *testing.T) {
			o := newOffice(t, identity.RoleOwner)
			seen := o.pay(t, tt.paid)
			late := o.repo.orders[seen.ID]
			late.BalanceDueAt = late.ProductionStart.Add(-100 * time.Hour)
			o.repo.orders[seen.ID] = late

			got, err := o.admin.PreviewReschedule(t.Context(), []string{seen.Code}, orders.Move{ShiftDays: 1})

			if err != nil {
				t.Fatal(err)
			}
			if p := got.Orders[0].Problem; (p == nil) != (tt.want == "") || (p != nil && p.Reason != tt.want) {
				t.Errorf("problem = %+v, want %q", p, tt.want)
			}
		})
	}
}

// The furthest one action moves orders: 60 days.
func TestReschedule_SixtyDays(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	moved := o.reschedule(t, o.later(60, o.pay(t, 49500)))
	if want := wib(7, 9, 0).AddDate(0, 0, 60); !moved[0].NewPickupAt.Equal(want) {
		t.Errorf("new pickup = %v, want %v", moved[0].NewPickupAt, want)
	}
}
