package inventory_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/catalog"
	"github.com/Zefanrakh/kue-preorder/internal/inventory"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
)

func wib(day, hour, minute int) time.Time {
	return time.Date(2026, time.October, day, hour, minute, 0, 0, clock.Jakarta)
}

func at(t time.Time) *time.Time { return &t }

// Every row of §12's table, at its edges. The batch is made on Wednesday
// 7 October; now is Tuesday 6 October, 18.00.
func TestCountable(t *testing.T) {
	wednesday, now := clock.Date{Year: 2026, Month: time.October, Day: 7}, wib(6, 18, 0)
	// forDay is a delivery ordered for d, checked on arrival an hour ago.
	forDay := func(d clock.Date) func(*inventory.Lot) {
		return func(l *inventory.Lot) { l.BatchDate, l.LastOKAt = &d, at(now.Add(-time.Hour)) }
	}
	lot := func(mut func(*inventory.Lot)) inventory.Lot {
		l := inventory.Lot{ID: uuid.New(), IngredientID: uuid.New(), ReceivedAt: wib(1, 9, 0), Status: inventory.LotAvailable, Balance: 500}
		if mut != nil {
			mut(&l)
		}
		return l
	}
	tests := []struct {
		name   string
		lot    inventory.Lot
		policy catalog.LeftoverPolicy
		want   bool
	}{
		{"auto, no expiry", lot(nil), catalog.LeftoverAuto, true},
		{"auto, good through the batch's day", lot(func(l *inventory.Lot) { l.ExpiresAt = at(wib(8, 0, 0)) }), catalog.LeftoverAuto, true},
		{"auto, expires during the batch's day", lot(func(l *inventory.Lot) { l.ExpiresAt = at(wib(7, 23, 59)) }), catalog.LeftoverAuto, false},
		{"auto, already expired", lot(func(l *inventory.Lot) { l.ExpiresAt = at(wib(5, 0, 0)) }), catalog.LeftoverAuto, false},
		{"confirm, checked 23h59m ago", lot(func(l *inventory.Lot) { l.LastOKAt = at(now.Add(-23*time.Hour - 59*time.Minute)) }), catalog.LeftoverConfirm, true},
		{"confirm, checked exactly 24h ago", lot(func(l *inventory.Lot) { l.LastOKAt = at(now.Add(-24 * time.Hour)) }), catalog.LeftoverConfirm, true},
		{"confirm, checked 24h01m ago", lot(func(l *inventory.Lot) { l.LastOKAt = at(now.Add(-24*time.Hour - time.Minute)) }), catalog.LeftoverConfirm, false},
		{"confirm, never checked", lot(nil), catalog.LeftoverConfirm, false},
		{"confirm, checked 'in the future'", lot(func(l *inventory.Lot) { l.LastOKAt = at(now.Add(time.Minute)) }), catalog.LeftoverConfirm, false},
		{"confirm, checked but expiring", lot(func(l *inventory.Lot) {
			l.LastOKAt, l.ExpiresAt = at(now.Add(-time.Hour)), at(wib(7, 12, 0))
		}), catalog.LeftoverConfirm, false},
		{"never, bought without an order", lot(func(l *inventory.Lot) { l.LastOKAt = at(now.Add(-time.Hour)) }), catalog.LeftoverNever, false},
		{"never, ordered for the batch", lot(forDay(wednesday)), catalog.LeftoverNever, true},
		{"never, ordered for the day before", lot(forDay(wednesday.AddDays(-1))), catalog.LeftoverNever, false},
		{"never, ordered for the day after", lot(forDay(wednesday.AddDays(1))), catalog.LeftoverNever, false},
		{"never, ordered for the batch, checked exactly 24h ago", lot(func(l *inventory.Lot) {
			l.BatchDate, l.LastOKAt = &wednesday, at(now.Add(-24*time.Hour))
		}), catalog.LeftoverNever, true},
		{"never, ordered for the batch, checked 24h01m ago", lot(func(l *inventory.Lot) {
			l.BatchDate, l.LastOKAt = &wednesday, at(now.Add(-24*time.Hour-time.Minute))
		}), catalog.LeftoverNever, false},
		{"never, ordered for the batch, never checked", lot(func(l *inventory.Lot) { l.BatchDate = &wednesday }), catalog.LeftoverNever, false},
		{"never, ordered for the batch but expiring on its day", lot(func(l *inventory.Lot) {
			l.BatchDate, l.LastOKAt, l.ExpiresAt = &wednesday, at(now.Add(-time.Hour)), at(wib(7, 12, 0))
		}), catalog.LeftoverNever, false},
		{"never, ordered for the batch but thrown away", lot(func(l *inventory.Lot) {
			l.BatchDate, l.LastOKAt, l.Status = &wednesday, at(now.Add(-time.Hour)), inventory.LotDiscarded
		}), catalog.LeftoverNever, false},
		{"auto, ordered for another day", lot(forDay(wednesday.AddDays(1))), catalog.LeftoverAuto, true},
		{"expired lot", lot(func(l *inventory.Lot) { l.Status = inventory.LotExpired }), catalog.LeftoverAuto, false},
		{"discarded lot", lot(func(l *inventory.Lot) { l.Status = inventory.LotDiscarded }), catalog.LeftoverAuto, false},
		{"nothing left", lot(func(l *inventory.Lot) { l.Balance = 0 }), catalog.LeftoverAuto, false},
		{"unknown policy", lot(nil), "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := inventory.Countable(tt.lot, tt.policy, wednesday, now); got != tt.want {
				t.Errorf("Countable() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestUsable_SumsPerIngredient(t *testing.T) {
	flour, egg, cream, unknown := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	now, wednesday := wib(6, 18, 0), clock.Date{Year: 2026, Month: time.October, Day: 7}
	thursday := wednesday.AddDays(1)
	lots := []inventory.Lot{
		{IngredientID: cream, Status: inventory.LotAvailable, Balance: 200, BatchDate: &wednesday, LastOKAt: at(now.Add(-time.Hour))},
		{IngredientID: cream, Status: inventory.LotAvailable, Balance: 300, BatchDate: &thursday, LastOKAt: at(now.Add(-time.Hour))},
		{IngredientID: cream, Status: inventory.LotAvailable, Balance: 50, LastOKAt: at(now.Add(-time.Hour))}, // bought without an order
		{IngredientID: flour, Status: inventory.LotAvailable, Balance: 300},
		{IngredientID: flour, Status: inventory.LotAvailable, Balance: 700},
		{IngredientID: egg, Status: inventory.LotAvailable, Balance: 6}, // unchecked
		{IngredientID: egg, Status: inventory.LotAvailable, Balance: 4, LastOKAt: at(now.Add(-time.Hour))},
		{IngredientID: unknown, Status: inventory.LotAvailable, Balance: 50},
	}
	policies := map[uuid.UUID]catalog.LeftoverPolicy{flour: catalog.LeftoverAuto, egg: catalog.LeftoverConfirm, cream: catalog.LeftoverNever}

	got := inventory.Usable(lots, policies, wednesday, now)

	want := map[uuid.UUID]inventory.Count{flour: {Shared: 1000}, egg: {Shared: 4}, cream: {Own: 200}}
	if len(got) != len(want) || got[flour] != want[flour] || got[egg] != want[egg] || got[cream] != want[cream] {
		t.Errorf("Usable() = %v, want 1,000 g of flour and 4 checked eggs shared, Wednesday's 200 ml of cream its own, nothing unknown", got)
	}
}

// A lot stops counting for a later day as Countable says: bought fresh for
// another day, at the end of that day; then its expiry, to the minute before
// midnight after that day; then its check of a perishable. The orders move
// to Saturday 10 October.
func TestLapseBy(t *testing.T) {
	saturday, checked := clock.Date{Year: 2026, Month: time.October, Day: 10}, wib(6, 18, 0)
	lot := func(expires, ok *time.Time) inventory.Lot {
		return inventory.Lot{ID: uuid.New(), Status: inventory.LotAvailable, Balance: 500, ExpiresAt: expires, LastOKAt: ok}
	}
	day := func(d int) clock.Date { return clock.Date{Year: 2026, Month: time.October, Day: d} }
	fresh := func(d clock.Date, expires *time.Time) inventory.Lot {
		l := lot(expires, nil)
		l.BatchDate = &d
		return l
	}
	checkedFresh := func(d clock.Date, ok time.Time) inventory.Lot {
		l := lot(nil, &ok)
		l.BatchDate = &d
		return l
	}
	tests := []struct {
		name   string
		lot    inventory.Lot
		policy catalog.LeftoverPolicy
		want   inventory.Lapse
		stops  bool
	}{
		{"expires the day before", lot(at(wib(9, 10, 0)), nil), catalog.LeftoverAuto, inventory.Lapse{At: wib(9, 10, 0), Expires: true}, true},
		{"expires on the day", lot(at(wib(10, 10, 0)), nil), catalog.LeftoverAuto, inventory.Lapse{At: wib(10, 10, 0), Expires: true}, true},
		{"expires a minute before midnight", lot(at(wib(10, 23, 59)), nil), catalog.LeftoverAuto, inventory.Lapse{At: wib(10, 23, 59), Expires: true}, true},
		{"expires at midnight after", lot(at(wib(11, 0, 0)), nil), catalog.LeftoverAuto, inventory.Lapse{}, false},
		{"no expiry, auto", lot(nil, nil), catalog.LeftoverAuto, inventory.Lapse{}, false},
		{"checked, lasting expiry", lot(at(wib(20, 0, 0)), at(checked)), catalog.LeftoverConfirm, inventory.Lapse{At: wib(7, 18, 0)}, true},
		{"expiry before the check runs out", lot(at(wib(7, 9, 0)), at(checked)), catalog.LeftoverConfirm, inventory.Lapse{At: wib(7, 9, 0), Expires: true}, true},
		{"expiry by then, after the check runs out", lot(at(wib(9, 9, 0)), at(checked)), catalog.LeftoverConfirm, inventory.Lapse{At: wib(9, 9, 0), Expires: true}, true},
		{"check running out a minute before midnight", lot(nil, at(wib(9, 23, 59))), catalog.LeftoverConfirm, inventory.Lapse{At: wib(10, 23, 59)}, true},
		{"check running out at midnight after", lot(nil, at(wib(10, 0, 0))), catalog.LeftoverConfirm, inventory.Lapse{}, false},
		{"a check means nothing to auto", lot(nil, at(checked)), catalog.LeftoverAuto, inventory.Lapse{}, false},
		{"bought fresh for Wednesday", fresh(day(7), at(wib(20, 0, 0))), catalog.LeftoverNever, inventory.Lapse{At: wib(8, 0, 0), FreshOnly: true}, true},
		{"bought fresh for Wednesday, expiring Friday", fresh(day(7), at(wib(9, 9, 0))), catalog.LeftoverNever, inventory.Lapse{At: wib(8, 0, 0), FreshOnly: true}, true},
		{"bought fresh for that very day", fresh(saturday, nil), catalog.LeftoverNever, inventory.Lapse{}, false},
		{"bought fresh for that day, expiring on it", fresh(saturday, at(wib(10, 10, 0))), catalog.LeftoverNever, inventory.Lapse{At: wib(10, 10, 0), Expires: true}, true},
		{"bought fresh for that day, check running out on it", checkedFresh(saturday, wib(9, 20, 0)), catalog.LeftoverNever, inventory.Lapse{At: wib(10, 20, 0)}, true},
		{"bought fresh for that day, check lasting", checkedFresh(saturday, wib(10, 1, 0)), catalog.LeftoverNever, inventory.Lapse{}, false},
		{"bought fresh without an order", lot(nil, nil), catalog.LeftoverNever, inventory.Lapse{FreshOnly: true}, true},
		{"a batch date means nothing to auto", fresh(day(7), nil), catalog.LeftoverAuto, inventory.Lapse{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, stops := inventory.LapseBy(tt.lot, tt.policy, saturday)
			if stops != tt.stops || !got.At.Equal(tt.want.At) || got.Expires != tt.want.Expires || got.FreshOnly != tt.want.FreshOnly {
				t.Errorf("LapseBy() = %+v, %t; want %+v, %t", got, stops, tt.want, tt.stops)
			}
		})
	}
}
