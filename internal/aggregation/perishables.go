package aggregation

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/catalog"
	"github.com/Zefanrakh/kue-preorder/internal/inventory"
	"github.com/Zefanrakh/kue-preorder/internal/orders"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
)

// Lots reads the stock's lots; inventory.Reader implements it.
type Lots interface {
	AvailableLots(ctx context.Context, tenantID uuid.UUID, ingredientIDs []uuid.UUID) ([]inventory.Lot, error)
}

// Perishables tells a preview of a move what the batches its orders leave
// count on that may not last until the day they move to (§16, M6.4). It
// changes nothing; it acts for no person and checks no roles, as orders has.
type Perishables struct {
	repo    Repository
	lots    Lots
	catalog Catalog
	clock   clock.Clock
}

// NewPerishables returns a Perishables over repo.
func NewPerishables(repo Repository, lots Lots, cat Catalog, clk clock.Clock) *Perishables {
	return &Perishables{repo: repo, lots: lots, catalog: cat, clock: clk}
}

// PerishablesAtRisk implements orders.Perishables with AtRisk for each
// move, from the batch's last computed shopping list and the lots as they
// are now. A batch not computed yet counts on nothing; a done one has used
// its stock up.
func (p *Perishables) PerishablesAtRisk(ctx context.Context, tenant uuid.UUID, moves []orders.BatchMove) ([]orders.PerishableRisk, error) {
	out := []orders.PerishableRisk{}
	if len(moves) == 0 {
		return out, nil
	}
	labels, err := p.catalog.Labels(ctx, tenant)
	if err != nil {
		return nil, err
	}
	type leaving struct {
		move  orders.BatchMove
		lines []Line
	}
	var batches []leaving
	var stocked []uuid.UUID
	for _, m := range moves {
		b, err := p.repo.GetBatch(ctx, tenant, m.From)
		if errors.Is(err, apperr.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read batch %s: %w", m.From, err)
		}
		if b.Status == BatchDone {
			continue
		}
		lines, err := p.repo.Lines(ctx, tenant, b.ID)
		if err != nil {
			return nil, fmt.Errorf("read shopping list of %s: %w", m.From, err)
		}
		for _, l := range lines {
			if labels.Ingredients[l.IngredientID].Perishable && l.UsableStock > 0 && !slices.Contains(stocked, l.IngredientID) {
				stocked = append(stocked, l.IngredientID)
			}
		}
		batches = append(batches, leaving{m, lines})
	}
	lots, err := p.lots.AvailableLots(ctx, tenant, stocked)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(batches, func(x, y leaving) int { return x.move.From.Compare(y.move.From) })
	now := p.clock.Now()
	for _, b := range batches {
		out = append(out, AtRisk(b.move, b.lines, lots, labels.Ingredients, now)...)
	}
	return out, nil
}

// AtRisk is the rule of M6.4 (§16, §12): what the batch of move.From counts
// on of each perishable ingredient that may not last until the end of
// move.To, the day its orders move to. Never more than the batch needs:
//
//   - its stock (UsableStock) is drawn from the lots that count for the
//     batch now, those stopping soonest first, expired ones before the rest
//     (drawStock): what expires by then, what arrived for it of an
//     ingredient always bought fresh (never), which counts for no other day
//     (#92), and what is still within its expiry but needs a new "masih
//     bagus" check by then;
//   - goods ordered for it that have not arrived, up to what the stock
//     leaves it needing: perishable, so a check made when they arrive runs
//     out before a later day, and bought fresh, for this batch alone.
//
// Ingredients that are not perishable never warn. Risks come by ingredient
// name, then reason.
func AtRisk(move orders.BatchMove, lines []Line, lots []inventory.Lot, ingredients map[uuid.UUID]catalog.Ingredient, now time.Time) []orders.PerishableRisk {
	byIngredient := map[uuid.UUID][]inventory.Lot{}
	for _, l := range lots {
		byIngredient[l.IngredientID] = append(byIngredient[l.IngredientID], l)
	}
	var out []orders.PerishableRisk
	for _, line := range lines {
		ing, ok := ingredients[line.IngredientID]
		if !ok || !ing.Perishable {
			continue
		}
		risk := func(qty int64, reason orders.PerishableReason, at *time.Time) {
			if qty > 0 {
				out = append(out, orders.PerishableRisk{
					BatchDate: move.From, NewProductionDate: move.To, IngredientID: line.IngredientID,
					Name: ing.Name, BaseUnit: ing.BaseUnit, Qty: qty, Reason: reason, StopsAt: at,
				})
			}
		}
		stock := min(line.UsableStock, line.Needed)
		expiring, fresh, lapsing := drawStock(stock, byIngredient[line.IngredientID], ing.LeftoverPolicy, move, now)
		risk(expiring.qty, orders.PerishableExpires, expiring.at)
		risk(lapsing.qty, orders.PerishableCheckLapses, lapsing.at)
		risk(min(line.Ordered, max(line.Needed-stock, 0)), orders.PerishableOrdered, nil)
		risk(fresh.qty, orders.PerishableFreshOnly, nil)
	}
	slices.SortStableFunc(out, func(x, y orders.PerishableRisk) int {
		return cmp.Or(cmp.Compare(x.Name, y.Name), compareIDs(x.IngredientID, y.IngredientID))
	})
	return out
}

// share is part of a batch's stock that stops counting, and the earliest
// moment a lot behind it does.
type share struct {
	qty int64
	at  *time.Time
}

func (s *share) add(qty int64, at time.Time) {
	s.qty += qty
	if s.at == nil || at.Before(*s.at) {
		s.at = &at
	}
}

// drawStock splits qty, what a batch counts on from stock, into what
// expires, what was bought fresh for the batch alone (never), and what
// needs a new check before move.To ends. Stock is not tied to lots (§11),
// so qty is drawn from the lots that count for the batch now, those that
// never count again first (expired, or bought fresh for move.From), then
// those whose check runs out first, then the rest: the worst case, as §12
// asks when in doubt. Stock no lot backs any more (thrown away since the
// batch was computed) is gone whatever the move, and is left out.
func drawStock(qty int64, lots []inventory.Lot, policy catalog.LeftoverPolicy, move orders.BatchMove, now time.Time) (expiring, fresh, lapsing share) {
	type candidate struct {
		lot   inventory.Lot
		lapse inventory.Lapse
		rank  int // 0 never counts again, 1 needs a check, 2 lasts
	}
	var cs []candidate
	for _, l := range lots {
		if !inventory.Countable(l, policy, move.From, now) {
			continue
		}
		c := candidate{lot: l, rank: 2}
		if lapse, stops := inventory.LapseBy(l, policy, move.To); stops {
			c.lapse, c.rank = lapse, 1
			if lapse.Expires || lapse.FreshOnly {
				c.rank = 0
			}
		}
		cs = append(cs, c)
	}
	slices.SortStableFunc(cs, func(x, y candidate) int {
		return cmp.Or(cmp.Compare(x.rank, y.rank), x.lapse.At.Compare(y.lapse.At))
	})
	for _, c := range cs {
		if qty <= 0 || c.rank == 2 {
			break
		}
		take := min(qty, c.lot.Balance)
		qty -= take
		switch {
		case c.lapse.FreshOnly:
			fresh.add(take, c.lapse.At)
		case c.lapse.Expires:
			expiring.add(take, c.lapse.At)
		default:
			lapsing.add(take, c.lapse.At)
		}
	}
	return expiring, fresh, lapsing
}
