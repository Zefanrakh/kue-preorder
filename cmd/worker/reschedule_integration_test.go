//go:build integration

package main

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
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
	return identity.Principal{AuthUserID: uuid.New(), TenantID: dbtest.DefaultTenantID, Roles: []identity.Role{identity.RoleOwner}}, nil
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
