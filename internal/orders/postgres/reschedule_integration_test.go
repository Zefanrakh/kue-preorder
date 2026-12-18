//go:build integration

package postgres_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Zefanrakh/kue-preorder/internal/orders"
	"github.com/Zefanrakh/kue-preorder/internal/orders/postgres"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

func record(days int32) orders.RescheduleRecord {
	return orders.RescheduleRecord{
		ID: uuid.New(), IdempotencyKey: uuid.New(), Request: `{"shift_days":2}`, Move: orders.Move{ShiftDays: days},
		Reason: orders.RescheduleShopClosed, By: uuid.New(), At: now,
	}
}

// moveTo is o picked up days later, and its schedule then.
func moveTo(o orders.Order, days int) (orders.RescheduledOrder, orders.Schedule) {
	shift := time.Duration(days) * 24 * time.Hour
	s := orders.Schedule{
		PickupAt: o.PickupAt.Add(shift), ProductionStart: o.ProductionStart.Add(shift), ProductionDate: o.ProductionDate.AddDays(days),
		ShoppingCutoffAt: o.ShoppingCutoffAt.Add(shift), BalanceDueAt: o.BalanceDueAt.Add(shift),
	}
	return orders.RescheduledOrder{
		ID: o.ID, OldPickupAt: o.PickupAt, NewPickupAt: s.PickupAt, OldProductionDate: o.ProductionDate, NewProductionDate: s.ProductionDate,
	}, s
}

func TestReschedule_StoresAndReads(t *testing.T) {
	d := dbtest.New(t)
	repo := postgres.NewRepository(d)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	o := insert(t, d, repo, tenant, order(newCustomer(t, d, tenant), orders.Confirmed, 7, wib(6, 19, 30)))
	first := record(2)

	if ok, err := repo.AddReschedule(ctx, tenant, first); err != nil || !ok {
		t.Fatalf("AddReschedule() = %v, %v", ok, err)
	}
	twin := record(3)
	twin.IdempotencyKey = first.IdempotencyKey
	if ok, err := repo.AddReschedule(ctx, tenant, twin); err != nil || ok {
		t.Errorf("AddReschedule(used key) = %v, %v; want false", ok, err)
	}
	m, s := moveTo(o, 2)
	if err := repo.MoveOrder(ctx, tenant, first, m, s); err != nil {
		t.Fatal(err)
	}

	got, err := repo.Get(ctx, tenant, o.ID)
	if err != nil || !got.PickupAt.Equal(wib(9, 9, 0)) || !got.ProductionStart.Equal(wib(9, 7, 30)) || got.ProductionDate != date(9) ||
		!got.ShoppingCutoffAt.Equal(wib(8, 19, 30)) || !got.BalanceDueAt.Equal(wib(8, 19, 30)) || !got.DPDueAt.Equal(o.DPDueAt) {
		t.Errorf("order = %+v, %v", got, err)
	}
	request, moved, err := repo.FindReschedule(ctx, tenant, first.IdempotencyKey)
	if err != nil || request != first.Request || len(moved) != 1 || moved[0].Code != o.Code || moved[0].CustomerID != o.CustomerID ||
		!moved[0].OldPickupAt.Equal(wib(7, 9, 0)) || !moved[0].NewPickupAt.Equal(wib(9, 9, 0)) ||
		moved[0].OldProductionDate != date(7) || moved[0].NewProductionDate != date(9) || moved[0].Status != orders.Confirmed {
		t.Errorf("FindReschedule() = %q, %+v, %v", request, moved, err)
	}
	if _, _, err := repo.FindReschedule(ctx, dbtest.CreateTenant(t, d, "Toko Lain"), first.IdempotencyKey); !errors.Is(err, apperr.ErrNotFound) {
		t.Errorf("another tenant's move: error = %v, want ErrNotFound", err)
	}

	// Moved again before the customer answered: only the last one waits.
	second := record(0)
	day := date(12)
	second.Move = orders.Move{NewDate: &day}
	if ok, err := repo.AddReschedule(ctx, tenant, second); err != nil || !ok {
		t.Fatalf("AddReschedule(to a date) = %v, %v", ok, err)
	}
	m, s = moveTo(got, 3)
	if err := repo.MoveOrder(ctx, tenant, second, m, s); err != nil {
		t.Fatal(err)
	}
	rows, err := d.Pool().Query(ctx, "select customer_response, respond_by, responded_at from order_reschedules order by new_pickup_at")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var answers []string
	for rows.Next() {
		var answer string
		var by, at *time.Time
		if err := rows.Scan(&answer, &by, &at); err != nil {
			t.Fatal(err)
		}
		if by != nil {
			t.Errorf("respond by %v, want none before the customer is told", by)
		}
		answers = append(answers, answer)
	}
	if len(answers) != 2 || answers[0] != "superseded" || answers[1] != "pending" {
		t.Errorf("answers = %v, want superseded, pending", answers)
	}

	latest, err := repo.LatestMove(ctx, tenant, o.ID)
	if err != nil || latest == nil || latest.Answer != orders.MovePending || latest.Reason != orders.RescheduleShopClosed || !latest.NewPickupAt.Equal(wib(12, 9, 0)) {
		t.Fatalf("LatestMove() = %+v, %v; want the second move", latest, err)
	}
	if ok, err := repo.Answer(ctx, tenant, latest.ID, orders.MoveDeclined, now); err != nil || !ok {
		t.Errorf("Answer() = %v, %v", ok, err)
	}
	if ok, err := repo.Answer(ctx, tenant, latest.ID, orders.MoveAccepted, now); err != nil || ok {
		t.Errorf("Answer(again) = %v, %v; want false", ok, err)
	}
	if got, err := repo.LatestMove(ctx, tenant, o.ID); err != nil || got.Answer != orders.MoveDeclined || got.AnsweredAt == nil {
		t.Errorf("after the answer: %+v, %v", got, err)
	}
	if got, err := repo.LatestMove(ctx, tenant, uuid.New()); err != nil || got != nil {
		t.Errorf("an order never moved: %+v, %v", got, err)
	}
}

// The orders about to leave a day do not hold its cutoff.
func TestBatchCutoffs_Except(t *testing.T) {
	d := dbtest.New(t)
	repo := postgres.NewRepository(d)
	tenant := dbtest.DefaultTenantID
	customer := newCustomer(t, d, tenant)
	early := insert(t, d, repo, tenant, order(customer, orders.Confirmed, 7, wib(6, 9, 0)))
	insert(t, d, repo, tenant, order(customer, orders.Confirmed, 7, wib(6, 19, 30)))
	alone := insert(t, d, repo, tenant, order(customer, orders.Confirmed, 8, wib(7, 19, 30)))

	got, err := repo.BatchCutoffs(t.Context(), tenant, date(6), date(10), []orders.Status{orders.Confirmed}, early.ID, alone.ID)

	if err != nil || len(got) != 1 || !got[date(7)].Equal(wib(6, 19, 30)) {
		t.Errorf("BatchCutoffs(except) = %v, %v; want only the 7th, at 19.30", got, err)
	}
}

// What the database refuses on its own, whatever the code does.
func TestRescheduleSchema_Constraints(t *testing.T) {
	d := dbtest.New(t)
	repo := postgres.NewRepository(d)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	o := insert(t, d, repo, tenant, order(newCustomer(t, d, tenant), orders.Confirmed, 7, wib(6, 19, 30)))
	r := record(2)
	if ok, err := repo.AddReschedule(ctx, tenant, r); err != nil || !ok {
		t.Fatal(ok, err)
	}
	other := dbtest.CreateTenant(t, d, "Toko Lain")
	request := `insert into reschedule_requests (id, tenant_id, idempotency_key, request, shift_days, new_date, reason_code, reason_text, created_by, created_at)
		values (gen_random_uuid(), $1, gen_random_uuid(), '{}', $2, $3, $4, $5, gen_random_uuid(), now())`
	move := `insert into order_reschedules (tenant_id, request_id, order_id, old_pickup_at, new_pickup_at, old_production_date, new_production_date, respond_by, notified_at, customer_response)
		values ($1, $2, $3, '2026-10-07 02:00Z', $4, '2026-10-07', $5, now(), now(), $6)`
	tests := map[string]struct {
		sql  string
		args []any
		code string
	}{
		"no move":                {request, []any{tenant, nil, nil, "illness", ""}, "23514"},
		"days and a date":        {request, []any{tenant, 2, "2026-10-09", "illness", ""}, "23514"},
		"zero days":              {request, []any{tenant, 0, nil, "illness", ""}, "23514"},
		"61 days":                {request, []any{tenant, 61, nil, "illness", ""}, "23514"},
		"unknown reason":         {request, []any{tenant, 2, nil, "bored", ""}, "23514"},
		"other without words":    {request, []any{tenant, 2, nil, "other", " "}, "23514"},
		"earlier":                {move, []any{tenant, r.ID, o.ID, "2026-10-06 02:00Z", "2026-10-06", "pending"}, "23514"},
		"same production day":    {move, []any{tenant, r.ID, o.ID, "2026-10-07 05:00Z", "2026-10-07", "pending"}, "23514"},
		"answered without a day": {move, []any{tenant, r.ID, o.ID, "2026-10-09 02:00Z", "2026-10-09", "accepted"}, "23514"},
		"another tenant":         {move, []any{other, r.ID, o.ID, "2026-10-09 02:00Z", "2026-10-09", "pending"}, "23503"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := d.Pool().Exec(ctx, tt.sql, tt.args...)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != tt.code {
				t.Errorf("error = %v, want SQLSTATE %s", err, tt.code)
			}
		})
	}
	if _, err := d.Pool().Exec(ctx, move, tenant, r.ID, o.ID, "2026-10-09 02:00Z", "2026-10-09", "pending"); err != nil {
		t.Errorf("a valid move: %v", err)
	}
}

// The first message starts the clock and later ones keep it; the sweep takes
// what is due, once, and leaves an ended order alone.
func TestReschedule_NotifyAndAccept(t *testing.T) {
	d := dbtest.New(t)
	repo := postgres.NewRepository(d)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	customer := newCustomer(t, d, tenant)
	going := insert(t, d, repo, tenant, order(customer, orders.Confirmed, 7, wib(6, 19, 30)))
	ended := insert(t, d, repo, tenant, order(customer, orders.Cancelled, 7, wib(6, 19, 30)))
	r := record(2)
	if ok, err := repo.AddReschedule(ctx, tenant, r); err != nil || !ok {
		t.Fatal(ok, err)
	}
	for _, o := range []orders.Order{going, ended} {
		m, s := moveTo(o, 2)
		if err := repo.MoveOrder(ctx, tenant, r, m, s); err != nil {
			t.Fatal(err)
		}
	}
	move := func(o orders.Order) *orders.OrderMove {
		t.Helper()
		m, err := repo.LatestMove(ctx, tenant, o.ID)
		if err != nil || m == nil {
			t.Fatal(m, err)
		}
		return m
	}
	statuses := []orders.Status{orders.AwaitingDP, orders.Confirmed}

	by, ok, err := repo.Notify(ctx, tenant, move(going).ID, now, now.Add(12*time.Hour))
	if err != nil || !ok || !by.Equal(now.Add(12*time.Hour)) {
		t.Fatalf("Notify() = %v, %v, %v", by, ok, err)
	}
	if by, ok, err := repo.Notify(ctx, tenant, move(going).ID, now.Add(time.Hour), now.Add(13*time.Hour)); err != nil || !ok || !by.Equal(now.Add(12*time.Hour)) {
		t.Errorf("Notify(again) = %v, %v, %v; want the first deadline", by, ok, err)
	}
	if _, _, err := repo.Notify(ctx, tenant, move(ended).ID, now, now.Add(12*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if ids, err := repo.AcceptUnanswered(ctx, tenant, now.Add(12*time.Hour-time.Second), statuses, 10); err != nil || len(ids) != 0 {
		t.Errorf("a second early: %v, %v", ids, err)
	}
	ids, err := repo.AcceptUnanswered(ctx, tenant, now.Add(12*time.Hour), statuses, 10)
	if err != nil || len(ids) != 1 || ids[0] != going.ID {
		t.Fatalf("AcceptUnanswered() = %v, %v; want the order still going", ids, err)
	}
	if m := move(going); m.Answer != orders.MoveAutoAccepted || m.AnsweredAt == nil {
		t.Errorf("move = %+v", m)
	}
	if m := move(ended); m.Answer != orders.MovePending {
		t.Errorf("the ended order's move = %+v, want it left alone", m)
	}
	if ids, _ := repo.AcceptUnanswered(ctx, tenant, now.Add(13*time.Hour), statuses, 10); len(ids) != 0 {
		t.Errorf("swept twice: %v", ids)
	}

	// Ended orders' moves, due first, never fill the sweep's limit.
	late := insert(t, d, repo, tenant, order(customer, orders.Confirmed, 8, wib(7, 19, 30)))
	r2 := record(2)
	if ok, err := repo.AddReschedule(ctx, tenant, r2); err != nil || !ok {
		t.Fatal(ok, err)
	}
	m, s := moveTo(late, 2)
	if err := repo.MoveOrder(ctx, tenant, r2, m, s); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.Notify(ctx, tenant, move(late).ID, now.Add(time.Hour), now.Add(13*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if ids, err := repo.AcceptUnanswered(ctx, tenant, now.Add(14*time.Hour), statuses, 1); err != nil || len(ids) != 1 || ids[0] != late.ID {
		t.Errorf("with the ended order's move due first and a limit of one: %v, %v; want the live order", ids, err)
	}
	if _, ok, err := repo.Notify(ctx, tenant, move(going).ID, now, now); err != nil || ok {
		t.Errorf("Notify(answered) = %v, %v; want false", ok, err)
	}
	if _, err := d.Pool().Exec(ctx, "update order_reschedules set respond_by = null where order_id = $1", ended.ID); err == nil {
		t.Error("a deadline without notified_at was accepted")
	}
}
