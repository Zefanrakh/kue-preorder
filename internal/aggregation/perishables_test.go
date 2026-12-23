package aggregation_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/aggregation"
	"github.com/Zefanrakh/kue-preorder/internal/catalog"
	"github.com/Zefanrakh/kue-preorder/internal/inventory"
	"github.com/Zefanrakh/kue-preorder/internal/orders"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
)

var (
	butter = uuid.MustParse("00000000-0000-0000-0000-0000000000b1")
	cream  = uuid.MustParse("00000000-0000-0000-0000-0000000000c1")
	sugar  = uuid.MustParse("00000000-0000-0000-0000-0000000000d1")
)

func ptr(t time.Time) *time.Time { return &t }

// pantryIngredients are butter (perishable, checked), fresh cream (always
// bought fresh), and sugar (keeps).
func pantryIngredients() map[uuid.UUID]catalog.Ingredient {
	return map[uuid.UUID]catalog.Ingredient{
		butter: {ID: butter, Name: "Butter", BaseUnit: catalog.Gram, Perishable: true, LeftoverPolicy: catalog.LeftoverConfirm},
		cream:  {ID: cream, Name: "Krim segar", BaseUnit: catalog.Millilitre, Perishable: true, LeftoverPolicy: catalog.LeftoverNever},
		sugar:  {ID: sugar, Name: "Gula", BaseUnit: catalog.Gram, LeftoverPolicy: catalog.LeftoverAuto},
	}
}

// butterLot is a lot of butter checked "masih bagus" on Tuesday at 08.00.
func butterLot(qty int64, expires *time.Time) inventory.Lot {
	return inventory.Lot{
		ID: uuid.New(), IngredientID: butter, Status: inventory.LotAvailable, Balance: qty,
		ExpiresAt: expires, LastOKAt: ptr(wib(6, 8, 0)),
	}
}

// describe writes a risk as the CMS would say it.
func describe(rs []orders.PerishableRisk) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = fmt.Sprintf("%s→%s %s %s %d %s", r.BatchDate, r.NewProductionDate, r.Name, r.Reason, r.Qty, r.BaseUnit)
		if r.StopsAt != nil {
			out[i] += " until " + r.StopsAt.In(clock.Jakarta).Format("02 15:04")
		}
	}
	return out
}

// creamLot is fresh cream that arrived for the batch of date on Tuesday at
// 08.00, checked on arrival.
func creamLot(qty int64, date clock.Date) inventory.Lot {
	return inventory.Lot{ID: uuid.New(), IngredientID: cream, Status: inventory.LotAvailable, Balance: qty, BatchDate: &date, LastOKAt: ptr(wib(6, 8, 0))}
}

// Wednesday's batch, moving to Saturday, counts on 500 g of butter: drawn
// from the lots that stop soonest, expired ones first, 450 g expires by
// Saturday and 50 g needs a new check; the 300 g ordered has not arrived.
// Of fresh cream, the 100 ml ordered and the 300 ml that arrived for it,
// which it counts as its stock, count for no other day. Sugar keeps; lots
// that do not count for Wednesday back nothing, Friday's cream among them.
func TestAtRisk(t *testing.T) {
	now := wib(6, 18, 0)
	lines := []aggregation.Line{
		{IngredientID: butter, Needed: 900, UsableStock: 500, Ordered: 300, ToBuy: 100, Status: aggregation.LineOrdered},
		{IngredientID: cream, Needed: 400, UsableStock: 300, Ordered: 100, Received: 300, Status: aggregation.LineOrdered},
		{IngredientID: sugar, Needed: 1000, UsableStock: 1000},
	}
	lots := []inventory.Lot{
		butterLot(400, ptr(wib(20, 0, 0))),                                                   // keeps; its check runs out Wednesday 08.00
		butterLot(250, ptr(wib(10, 12, 0))),                                                  // expires on Saturday
		butterLot(100, ptr(wib(7, 10, 0))),                                                   // expires on Wednesday: not counted for it
		butterLot(200, ptr(wib(9, 10, 0))),                                                   // expires on Friday
		{ID: uuid.New(), IngredientID: butter, Status: inventory.LotAvailable, Balance: 300}, // never checked
		{ID: uuid.New(), IngredientID: sugar, Status: inventory.LotAvailable, Balance: 1000, ExpiresAt: ptr(wib(8, 0, 0))},
		creamLot(300, day(7)),
		creamLot(200, day(9)), // Friday's
		{ID: uuid.New(), IngredientID: cream, Status: inventory.LotAvailable, Balance: 1000}, // bought without an order
	}

	got := aggregation.AtRisk(orders.BatchMove{From: day(7), To: day(10)}, lines, lots, pantryIngredients(), now)

	want := []string{
		"2026-10-07→2026-10-10 Butter expires 450 g until 09 10:00",
		"2026-10-07→2026-10-10 Butter check_lapses 50 g until 07 08:00",
		"2026-10-07→2026-10-10 Butter ordered 300 g",
		"2026-10-07→2026-10-10 Krim segar ordered 100 ml",
		"2026-10-07→2026-10-10 Krim segar fresh_only 300 ml",
	}
	if d := describe(got); !slices.Equal(d, want) {
		t.Errorf("AtRisk() =\n%v\nwant\n%v", d, want)
	}
	if got[0].IngredientID != butter || got[3].IngredientID != cream {
		t.Errorf("ingredient ids = %v, %v", got[0].IngredientID, got[3].IngredientID)
	}
}

// The day a lot expires decides, as in §12: expiring the day before the new
// production date, or during it, it is lost; expiring at midnight after,
// it lasts and only needs a new check.
func TestAtRisk_ExpiryBoundary(t *testing.T) {
	tests := map[string]struct {
		expires time.Time
		want    string
	}{
		"the day before":       {wib(9, 23, 0), "2026-10-07→2026-10-10 Butter expires 100 g until 09 23:00"},
		"on the day":           {wib(10, 8, 0), "2026-10-07→2026-10-10 Butter expires 100 g until 10 08:00"},
		"at midnight after it": {wib(11, 0, 0), "2026-10-07→2026-10-10 Butter check_lapses 100 g until 07 08:00"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			lines := []aggregation.Line{{IngredientID: butter, Needed: 100, UsableStock: 100}}
			got := aggregation.AtRisk(orders.BatchMove{From: day(7), To: day(10)}, lines, []inventory.Lot{butterLot(100, &tt.expires)}, pantryIngredients(), wib(6, 18, 0))
			if d := describe(got); !slices.Equal(d, []string{tt.want}) {
				t.Errorf("AtRisk() = %v, want %v", d, tt.want)
			}
		})
	}
}

// A batch never warns of more than it needs: goods ordered or bought fresh
// beyond the need were not bought for its orders, and stock is drawn only
// up to what the batch counts on, from the lot that stops first. Cream that
// arrived and was thrown away since is gone whatever the move.
func TestAtRisk_NeverMoreThanNeeded(t *testing.T) {
	lines := []aggregation.Line{
		{IngredientID: butter, Needed: 300, UsableStock: 300, Ordered: 500, Status: aggregation.LineOrdered},
		{IngredientID: cream, Needed: 200, UsableStock: 200, Ordered: 150, Received: 1000, Status: aggregation.LineOrdered},
	}
	// The newer lot expires first, so the batch's 300 g comes from it.
	lots := []inventory.Lot{butterLot(1000, ptr(wib(8, 12, 0))), butterLot(400, ptr(wib(8, 6, 0))), creamLot(1000, day(7))}
	move := orders.BatchMove{From: day(7), To: day(9)}

	got := aggregation.AtRisk(move, lines, lots, pantryIngredients(), wib(6, 18, 0))

	want := []string{
		"2026-10-07→2026-10-09 Butter expires 300 g until 08 06:00",
		"2026-10-07→2026-10-09 Krim segar fresh_only 200 ml",
	}
	if d := describe(got); !slices.Equal(d, want) {
		t.Errorf("AtRisk() = %v, want %v", d, want)
	}
	noLongerNeeded := []aggregation.Line{{IngredientID: cream, Received: 500, Status: aggregation.LineReceived}}
	if got := aggregation.AtRisk(move, noLongerNeeded, []inventory.Lot{creamLot(500, day(7))}, pantryIngredients(), wib(6, 18, 0)); len(got) != 0 {
		t.Errorf("cream no longer needed: %v, want nothing", describe(got))
	}
	thrownAway := []aggregation.Line{{IngredientID: cream, Needed: 300, UsableStock: 300, Received: 300, Status: aggregation.LineReceived}}
	if got := aggregation.AtRisk(move, thrownAway, nil, pantryIngredients(), wib(6, 18, 0)); len(got) != 0 {
		t.Errorf("cream thrown away: %v, want nothing", describe(got))
	}
}

// lotShelf is the stock's lots, and the ingredients they were asked for.
type lotShelf struct {
	lots  []inventory.Lot
	asked [][]uuid.UUID
}

func (s *lotShelf) AvailableLots(_ context.Context, _ uuid.UUID, ids []uuid.UUID) ([]inventory.Lot, error) {
	s.asked = append(s.asked, slices.Clone(ids))
	return s.lots, nil
}

// The batches the orders leave are read as last computed, by date; one not
// computed yet or already done warns of nothing, and lots are read once,
// only for the perishables a batch counts on from stock.
func TestPerishables_ReadsEachBatchLeft(t *testing.T) {
	repo := newMemBatches()
	cat := newKitchen()
	cat.labels.Ingredients = pantryIngredients()
	for _, d := range []int{7, 8} {
		if err := repo.EnsureBatch(t.Context(), tenant, day(d), wib(5, 9, 0)); err != nil {
			t.Fatal(err)
		}
		repo.lines[repo.batches[day(d)].ID] = map[uuid.UUID]aggregation.Line{
			butter: {IngredientID: butter, Needed: 100, UsableStock: 100},
			sugar:  {IngredientID: sugar, Needed: 100, UsableStock: 100},
			cream:  {IngredientID: cream, Needed: 50, Ordered: 50, Status: aggregation.LineOrdered},
		}
	}
	repo.batches[day(7)].Status = aggregation.BatchDone
	lots := &lotShelf{lots: []inventory.Lot{butterLot(500, ptr(wib(9, 12, 0)))}}
	p := aggregation.NewPerishables(repo, lots, cat, clock.NewFake(wib(6, 18, 0)))

	got, err := p.PerishablesAtRisk(t.Context(), tenant, []orders.BatchMove{{From: day(9), To: day(12)}, {From: day(8), To: day(11)}, {From: day(7), To: day(10)}})

	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"2026-10-08→2026-10-11 Butter expires 100 g until 09 12:00",
		"2026-10-08→2026-10-11 Krim segar ordered 50 ml",
	}
	if d := describe(got); !slices.Equal(d, want) {
		t.Errorf("PerishablesAtRisk() = %v, want %v", d, want)
	}
	if len(lots.asked) != 1 || !slices.Equal(lots.asked[0], []uuid.UUID{butter}) {
		t.Errorf("lots asked for %v, want butter once", lots.asked)
	}

	none, err := p.PerishablesAtRisk(t.Context(), tenant, nil)
	if err != nil || none == nil || len(none) != 0 || len(lots.asked) != 1 {
		t.Errorf("no moves: %v, %v; lots asked %d times", none, err, len(lots.asked))
	}
}
