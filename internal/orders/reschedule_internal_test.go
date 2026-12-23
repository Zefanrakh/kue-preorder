package orders

import (
	"slices"
	"testing"
	"time"

	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
)

// Orders leaving one batch for different days are checked against the
// latest: what lasts until then lasts for all of them.
func TestBatchMoves_LatestDay(t *testing.T) {
	d := func(day int) clock.Date { return clock.Date{Year: 2026, Month: time.October, Day: day} }
	moving := func(from, to int) RescheduledOrder {
		return RescheduledOrder{Status: Confirmed, OldProductionDate: d(from), NewProductionDate: d(to)}
	}
	for _, list := range [][]RescheduledOrder{
		{moving(7, 9), moving(7, 8), moving(6, 7)},
		{moving(6, 7), moving(7, 8), moving(7, 9)},
	} {
		if got, want := batchMoves(list), []BatchMove{{d(6), d(7)}, {d(7), d(9)}}; !slices.Equal(got, want) {
			t.Errorf("batchMoves(%v) = %v, want %v", list, got, want)
		}
	}
}
