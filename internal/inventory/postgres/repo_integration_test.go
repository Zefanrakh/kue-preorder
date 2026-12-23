//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Zefanrakh/kue-preorder/internal/inventory"
	"github.com/Zefanrakh/kue-preorder/internal/inventory/postgres"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

var now = time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)

// ingredient writes an ingredient straight to the table: the catalog is
// another module.
func ingredient(t *testing.T, d *db.DB, tenant uuid.UUID, name string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := d.Pool().QueryRow(t.Context(), `insert into ingredients (tenant_id, name, base_unit) values ($1, $2, 'g') returning id`, tenant, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// receive stores a lot of qty as the service does.
func receive(t *testing.T, repo *postgres.Repository, tenant, ing uuid.UUID, qty int64, received time.Time, expires *time.Time) inventory.Lot {
	t.Helper()
	l := inventory.Lot{ID: uuid.New(), IngredientID: ing, ReceivedAt: received, ExpiresAt: expires, Status: inventory.LotAvailable, Source: inventory.SourceManual}
	if err := repo.InsertLot(t.Context(), tenant, l, uuid.New(), received); err != nil {
		t.Fatal(err)
	}
	if err := repo.InsertMovement(t.Context(), tenant, inventory.Movement{LotID: l.ID, IngredientID: ing, Kind: inventory.MoveReceive, Qty: qty, ActorID: uuid.New(), At: received}); err != nil {
		t.Fatal(err)
	}
	return l
}

func pgCode(err error) string {
	var e *pgconn.PgError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// Balances are the sum of the ledger, lots come oldest first with their
// latest ok check, and another tenant sees nothing.
func TestLots(t *testing.T) {
	d := dbtest.New(t)
	repo := postgres.NewRepository(d)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	flour, egg := ingredient(t, d, tenant, "Tepung"), ingredient(t, d, tenant, "Telur")
	older := receive(t, repo, tenant, flour, 300, now.Add(-48*time.Hour), nil)
	newer := receive(t, repo, tenant, flour, 1000, now, nil)
	eggs := receive(t, repo, tenant, egg, 12, now, nil)
	noErr(t, repo.InsertMovement(ctx, tenant, inventory.Movement{LotID: newer.ID, IngredientID: flour, Kind: inventory.MoveAdjust, Qty: -250, Reason: "opname", ActorID: uuid.New(), At: now}))
	for _, at := range []time.Time{now.Add(-time.Hour), now} {
		noErr(t, repo.InsertCheck(ctx, tenant, inventory.Check{LotID: eggs.ID, OK: true, CheckedBy: uuid.New(), At: at}))
	}
	noErr(t, repo.InsertCheck(ctx, tenant, inventory.Check{LotID: eggs.ID, Reason: inventory.DiscardSmell, CheckedBy: uuid.New(), At: now.Add(time.Hour)}))

	lots, err := repo.Lots(ctx, tenant, []uuid.UUID{flour}, []inventory.LotStatus{inventory.LotAvailable})
	if err != nil || len(lots) != 2 || lots[0].ID != older.ID || lots[0].Balance != 300 || lots[1].Balance != 750 {
		t.Errorf("Lots(flour) = %+v, %v; want 300 then 750, oldest first", lots, err)
	}
	all, err := repo.Lots(ctx, tenant, nil, []inventory.LotStatus{inventory.LotAvailable})
	if err != nil || len(all) != 3 {
		t.Errorf("Lots(all) = %d, %v; want 3", len(all), err)
	}
	got, err := repo.GetLot(ctx, tenant, eggs.ID)
	if err != nil || got.LastOKAt == nil || !got.LastOKAt.Equal(now) || got.Balance != 12 {
		t.Errorf("GetLot(eggs) = %+v, %v; want the latest ok check, not the later discard", got, err)
	}
	other := dbtest.CreateTenant(t, d, "Toko Lain")
	if lots, _ := repo.Lots(ctx, other, nil, []inventory.LotStatus{inventory.LotAvailable}); len(lots) != 0 {
		t.Errorf("another tenant sees %d lots", len(lots))
	}
}

// The ledger cannot be edited or erased, and a movement cannot claim
// another ingredient than its lot's.
// The reader a reschedule preview uses (M6.4) gives the available lots of
// the ingredients asked for, with their balance and latest ok check; asked
// for none, it gives none, not every lot of the shop.
func TestReader_AvailableLots(t *testing.T) {
	d := dbtest.New(t)
	repo := postgres.NewRepository(d)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	butter, flour := ingredient(t, d, tenant, "Butter"), ingredient(t, d, tenant, "Tepung")
	expires := now.Add(72 * time.Hour)
	kept := receive(t, repo, tenant, butter, 500, now.Add(-time.Hour), &expires)
	thrown := receive(t, repo, tenant, butter, 200, now.Add(-2*time.Hour), nil)
	receive(t, repo, tenant, flour, 1000, now, nil)
	noErr(t, repo.InsertCheck(ctx, tenant, inventory.Check{LotID: kept.ID, OK: true, CheckedBy: uuid.New(), At: now}))
	noErr(t, repo.SetLotStatus(ctx, tenant, thrown.ID, inventory.LotDiscarded, now))
	reader := inventory.NewReader(repo, nil, nil)

	lots, err := reader.AvailableLots(ctx, tenant, []uuid.UUID{butter})

	if err != nil || len(lots) != 1 || lots[0].ID != kept.ID || lots[0].Balance != 500 ||
		lots[0].ExpiresAt == nil || !lots[0].ExpiresAt.Equal(expires) || lots[0].LastOKAt == nil || !lots[0].LastOKAt.Equal(now) {
		t.Errorf("AvailableLots(butter) = %+v, %v; want the kept lot, checked", lots, err)
	}
	if none, err := reader.AvailableLots(ctx, tenant, nil); err != nil || len(none) != 0 {
		t.Errorf("AvailableLots(none) = %d lots, %v; want none", len(none), err)
	}
}

func TestLedgerIsAppendOnly(t *testing.T) {
	d := dbtest.New(t)
	repo := postgres.NewRepository(d)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	flour, egg := ingredient(t, d, tenant, "Tepung"), ingredient(t, d, tenant, "Telur")
	l := receive(t, repo, tenant, flour, 1000, now, nil)

	for _, sql := range []string{"update stock_movements set qty = 1", "delete from stock_movements"} {
		if _, err := d.Pool().Exec(ctx, sql); pgCode(err) != "23001" {
			t.Errorf("%s: error = %v, want restrict_violation", sql, err)
		}
	}
	err := repo.InsertMovement(ctx, tenant, inventory.Movement{LotID: l.ID, IngredientID: egg, Kind: inventory.MoveReceive, Qty: 5, ActorID: uuid.New(), At: now})
	if pgCode(err) != "23503" {
		t.Errorf("a movement for the wrong ingredient: error = %v, want a foreign key violation", err)
	}
	for name, m := range map[string]inventory.Movement{
		"waste in":             {Kind: inventory.MoveWaste, Qty: 5, Reason: "bau"},
		"receive out":          {Kind: inventory.MoveReceive, Qty: -5},
		"adjust without why":   {Kind: inventory.MoveAdjust, Qty: -5},
		"waste without reason": {Kind: inventory.MoveWaste, Qty: -5},
	} {
		m.LotID, m.IngredientID, m.ActorID, m.At = l.ID, flour, uuid.New(), now
		if err := repo.InsertMovement(ctx, tenant, m); pgCode(err) != "23514" {
			t.Errorf("%s: error = %v, want a check violation", name, err)
		}
	}
}

func TestExpireLots(t *testing.T) {
	d := dbtest.New(t)
	repo := postgres.NewRepository(d)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	flour := ingredient(t, d, tenant, "Tepung")
	past, later := now.Add(-time.Minute), now.Add(time.Hour)
	stale := receive(t, repo, tenant, flour, 100, now.Add(-72*time.Hour), &past)
	receive(t, repo, tenant, flour, 100, now.Add(-72*time.Hour), &later)
	receive(t, repo, tenant, flour, 100, now.Add(-72*time.Hour), nil)

	n, err := repo.ExpireLots(ctx, tenant, now)

	if err != nil || n != 1 {
		t.Fatalf("ExpireLots() = %d, %v; want 1", n, err)
	}
	if l, _ := repo.GetLot(ctx, tenant, stale.ID); l.Status != inventory.LotExpired || l.Balance != 100 {
		t.Errorf("stale lot = %+v, want expired with its stock still in the ledger", l)
	}
	if n, _ := repo.ExpireLots(ctx, tenant, now); n != 0 {
		t.Errorf("second run = %d, want 0", n)
	}
}

// A key is claimed once per tenant and RPC; claiming it again returns the
// first request.
func TestClaimRequest(t *testing.T) {
	d := dbtest.New(t)
	repo := postgres.NewRepository(d)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	key := uuid.New()
	first := inventory.Request{Kind: inventory.RequestReceive, Key: key, Body: `{"qty":1}`, ResultID: uuid.New(), ActorID: uuid.New(), At: now}

	held, claimed, err := repo.ClaimRequest(ctx, tenant, first)
	if err != nil || !claimed || held.ResultID != first.ResultID {
		t.Fatalf("first claim = %+v, %v, %v; want claimed", held, claimed, err)
	}
	retry := first
	retry.Body, retry.ResultID = `{"qty":2}`, uuid.New()
	held, claimed, err = repo.ClaimRequest(ctx, tenant, retry)
	if err != nil || claimed || held.ResultID != first.ResultID || held.Body != first.Body || !held.At.Equal(now) {
		t.Errorf("second claim = %+v, %v, %v; want the first request back", held, claimed, err)
	}

	count := first
	count.Kind = inventory.RequestCount
	if _, claimed, err := repo.ClaimRequest(ctx, tenant, count); err != nil || !claimed {
		t.Errorf("same key for a count: claimed %v, %v; want its own claim", claimed, err)
	}
	other := dbtest.CreateTenant(t, d, "Toko Lain")
	if _, claimed, err := repo.ClaimRequest(ctx, other, first); err != nil || !claimed {
		t.Errorf("same key in another tenant: claimed %v, %v; want its own claim", claimed, err)
	}
}

// Changes to one ingredient take turns under its lock, inside the caller's
// transaction.
func TestLockIngredientJoinsTheTransaction(t *testing.T) {
	d := dbtest.New(t)
	repo := postgres.NewRepository(d)
	flour := ingredient(t, d, dbtest.DefaultTenantID, "Tepung")
	err := d.Tx(t.Context(), func(ctx context.Context) error {
		if err := repo.LockIngredient(ctx, flour); err != nil {
			return err
		}
		return repo.LockIngredient(ctx, flour) // re-entrant within one transaction
	})
	noErr(t, err)
}

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
