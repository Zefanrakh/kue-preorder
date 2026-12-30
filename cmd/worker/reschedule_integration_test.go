//go:build integration

package main

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/inventory"
	inventorypg "github.com/Zefanrakh/kue-preorder/internal/inventory/postgres"
	"github.com/Zefanrakh/kue-preorder/internal/orders"
	orderspg "github.com/Zefanrakh/kue-preorder/internal/orders/postgres"
	"github.com/Zefanrakh/kue-preorder/internal/payments"
	paymentspg "github.com/Zefanrakh/kue-preorder/internal/payments/postgres"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
	"github.com/Zefanrakh/kue-preorder/internal/scheduling"
	schedulingpg "github.com/Zefanrakh/kue-preorder/internal/scheduling/postgres"
)

type owner struct{}

func (owner) Principal(context.Context) (identity.Principal, error) {
	return identity.Principal{AuthUserID: uuid.New(), TenantID: dbtest.DefaultTenantID, Roles: []identity.Role{identity.RoleOwner}, MFA: true}, nil
}

// Five orders of Thursday move to Saturday in one action (§23): both
// batches are computed again, Thursday's list empties and Saturday's holds
// all ten donuts, and each balance is billed until its new deadline. The
// events sent again change nothing.
func TestWorker_ReschedulesFiveOrders(t *testing.T) {
	d := dbtest.New(t)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	repo := orderspg.NewRepository(d)
	ledger := payments.NewLedger(paymentspg.NewRepository(d))
	now := wib(5, 10, 0)

	first := placed(t, d, now)
	flour := withRecipe(t, d, first)
	list := []orders.Order{first}
	for i := range 4 {
		o := first
		later := time.Duration(i+1) * time.Hour
		o.ID, o.Code, o.PickupAt, o.ProductionStart = uuid.New(), orders.NewCode(), first.PickupAt.Add(later), first.ProductionStart.Add(later)
		if ok, err := repo.Insert(ctx, tenant, o, uuid.New(), now); err != nil || !ok {
			t.Fatalf("Insert() = %v, %v", ok, err)
		}
		list = append(list, o)
	}
	_, err := d.Pool().Exec(ctx, "update orders set status = 'confirmed', payment_status = 'dp_paid'")
	noErr(t, err)
	for _, o := range list {
		emit(t, d, "order.confirmed", o, now)
	}
	publisher := start(t, d, now)
	_, err = publisher.PublishBatch(ctx)
	noErr(t, err)

	needed := func(date string) int64 {
		var n int64
		noErr(t, d.Pool().QueryRow(ctx, `select coalesce(sum(r.qty_needed), 0)::bigint from batch_requirements r
			join production_batches b on b.id = r.batch_id where b.batch_date = $1 and r.ingredient_id = $2`, date, flour).Scan(&n))
		return n
	}
	billed := func(due time.Time) int {
		var n int
		noErr(t, d.Pool().QueryRow(ctx, `select count(*) from payments where kind = 'balance' and status = 'pending' and expires_at = $1
			and checkout_url is not null`, due).Scan(&n))
		return n
	}
	eventually(t, "Thursday's list and invoices", func() bool { return needed("2026-10-08") == 500 && billed(wib(7, 19, 30)) == 5 })

	admin := orders.NewAdmin(orders.AdminDeps{
		Repo: repo, Ledger: ledger, Principals: owner{}, Schedules: scheduling.NewReader(schedulingpg.NewRepository(d)),
		Tx: d, Clock: clock.NewFake(now.Add(time.Hour)),
	})
	req := orders.RescheduleRequest{IdempotencyKey: uuid.New(), Move: orders.Move{ShiftDays: 2}, Reason: orders.RescheduleEquipment}
	for _, o := range list {
		req.Items = append(req.Items, orders.RescheduleItem{Code: o.Code, PickupAt: o.PickupAt})
	}
	moved, err := admin.Reschedule(ctx, req)
	noErr(t, err)
	if len(moved) != 5 {
		t.Fatalf("moved %d orders, want 5", len(moved))
	}
	_, err = publisher.PublishBatch(ctx)
	noErr(t, err)

	both := func() bool {
		return needed("2026-10-08") == 0 && needed("2026-10-10") == 500 && billed(wib(9, 19, 30)) == 5 && billed(wib(7, 19, 30)) == 0
	}
	eventually(t, "Saturday's list and invoices", both)

	_, err = d.Pool().Exec(ctx, "update outbox set published_at = null where event_type = 'order.rescheduled'")
	noErr(t, err)
	if n, err := publisher.PublishBatch(ctx); err != nil || n != 5 {
		t.Fatalf("PublishBatch(again) = %d, %v; want the five moves", n, err)
	}
	eventually(t, "the jobs sent again", func() bool {
		var open int
		err := d.Pool().QueryRow(ctx, "select count(*) from river.river_job where state not in ('completed', 'cancelled', 'discarded') and kind in ('recompute-batch', 'create-balance-invoice')").Scan(&open)
		return err == nil && open == 0
	})
	if !both() {
		t.Error("the moves sent again changed a list or billed twice")
	}
}

// Orders of two days move at once, with flour in stock for only one of them,
// over and over: however the jobs interleave, the two new days never count
// the same flour, and one of them buys (#79).
func TestWorker_MovedDaysNeverShareTheStock(t *testing.T) {
	d := dbtest.New(t)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	repo := orderspg.NewRepository(d)
	now := wib(5, 10, 0)

	first := placed(t, d, now)
	flour := withRecipe(t, d, first)
	second := first
	second.ID, second.Code = uuid.New(), orders.NewCode()
	day := 24 * time.Hour
	second.PickupAt, second.ProductionStart, second.ProductionDate = first.PickupAt.Add(day), first.ProductionStart.Add(day), first.ProductionDate.AddDays(1)
	second.ShoppingCutoffAt, second.BalanceDueAt = first.ShoppingCutoffAt.Add(day), first.BalanceDueAt.Add(day)
	if ok, err := repo.Insert(ctx, tenant, second, uuid.New(), now); err != nil || !ok {
		t.Fatalf("Insert() = %v, %v", ok, err)
	}
	_, err := d.Pool().Exec(ctx, "update orders set status = 'confirmed', payment_status = 'paid_in_full'")
	noErr(t, err)
	lot := inventory.Lot{ID: uuid.New(), IngredientID: flour, ReceivedAt: now, Status: inventory.LotAvailable, Source: inventory.SourceManual}
	stock := inventorypg.NewRepository(d)
	noErr(t, stock.InsertLot(ctx, tenant, lot, uuid.New(), now))
	noErr(t, stock.InsertMovement(ctx, tenant, inventory.Movement{LotID: lot.ID, IngredientID: flour, Kind: inventory.MoveReceive, Qty: 100, ActorID: uuid.New(), At: now}))
	emit(t, d, "order.confirmed", first, now)
	emit(t, d, "order.confirmed", second, now)
	publisher := start(t, d, now)
	admin := orders.NewAdmin(orders.AdminDeps{
		Repo: repo, Ledger: payments.NewLedger(paymentspg.NewRepository(d)), Principals: owner{}, Tx: d, Clock: clock.NewFake(now),
		Schedules: scheduling.NewReader(schedulingpg.NewRepository(d)),
	})
	settled := func() bool {
		var open int
		err := d.Pool().QueryRow(ctx, "select count(*) from river.river_job where state not in ('completed', 'cancelled', 'discarded') and kind = 'recompute-batch'").Scan(&open)
		return err == nil && open == 0
	}

	for round := range 12 {
		if _, err := publisher.PublishBatch(ctx); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the batches computed", settled)
		var usable, toBuy int64
		noErr(t, d.Pool().QueryRow(ctx, "select coalesce(sum(qty_usable_stock), 0)::bigint, coalesce(sum(qty_to_buy), 0)::bigint from batch_requirements where ingredient_id = $1", flour).Scan(&usable, &toBuy))
		if usable != 100 || toBuy != 100 {
			t.Fatalf("round %d: the days count %d g of the 100 g in stock and buy %d g, want 100 and 100", round, usable, toBuy)
		}
		req := orders.RescheduleRequest{IdempotencyKey: uuid.New(), Move: orders.Move{ShiftDays: 2}, Reason: orders.RescheduleShopClosed}
		for _, id := range []uuid.UUID{first.ID, second.ID} {
			o, err := repo.Get(ctx, tenant, id)
			noErr(t, err)
			req.Items = append(req.Items, orders.RescheduleItem{Code: o.Code, PickupAt: o.PickupAt})
		}
		_, err := admin.Reschedule(ctx, req)
		noErr(t, err)
	}
}

// The worker's minute sweep counts a move nobody answered as accepted once
// the customer's 12 hours from the message are over.
func TestWorker_AcceptsUnansweredMoves(t *testing.T) {
	d := dbtest.New(t)
	ctx := t.Context()
	now := wib(5, 10, 0)
	o := placed(t, d, now)
	// The DP is in, so the DP sweep has nothing to end, and the balance is due
	// after the customer's 12 hours.
	_, err := d.Pool().Exec(ctx, "update payments set status = 'paid', paid_at = $2 where order_id = $1", o.ID, now)
	noErr(t, err)
	_, err = d.Pool().Exec(ctx, "update orders set status = 'confirmed', payment_status = 'dp_paid' where id = $1", o.ID)
	noErr(t, err)
	admin := orders.NewAdmin(orders.AdminDeps{
		Repo: orderspg.NewRepository(d), Ledger: payments.NewLedger(paymentspg.NewRepository(d)), Principals: owner{}, Tx: d,
		Clock: clock.NewFake(now), Schedules: scheduling.NewReader(schedulingpg.NewRepository(d)),
	})
	_, err = admin.Reschedule(ctx, orders.RescheduleRequest{
		IdempotencyKey: uuid.New(), Move: orders.Move{ShiftDays: 2}, Reason: orders.RescheduleIllness,
		Items: []orders.RescheduleItem{{Code: o.Code, PickupAt: o.PickupAt}},
	})
	noErr(t, err)
	_, err = admin.MoveMessages(ctx, []string{o.Code})
	noErr(t, err)

	start(t, d, now.Add(scheduling.DefaultSettings().RescheduleAnswerWithin()))

	eventually(t, "the move accepted", func() bool {
		var answer string
		err := d.Pool().QueryRow(ctx, "select customer_response from order_reschedules where order_id = $1", o.ID).Scan(&answer)
		return err == nil && answer == "auto_accepted"
	})
}
