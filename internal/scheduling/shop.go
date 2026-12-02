package scheduling

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
)

// maxCalendarRange bounds one request for the storefront's calendar, in
// days: a calendar shows a month or two.
const maxCalendarRange = 92

// CutoffSource gives the shopping cutoff of each production date that has
// orders counting for production, as checkout reads it; orders.Reader
// implements it.
type CutoffSource interface {
	BatchCutoffs(ctx context.Context, tenantID uuid.UUID, from, to clock.Date) (map[clock.Date]time.Time, error)
}

// ShopSchedule is what the storefront's calendar shows before a cart is
// known: when customers may pick up, today, and the days that take no
// order.
type ShopSchedule struct {
	PickupStart, PickupEnd TimeOfDay
	Today                  clock.Date
	// Unavailable comes in date order.
	Unavailable []Unavailable
}

// Shop serves the schedule to the storefront. It is public: it acts for
// the tenant of the request and checks no roles.
type Shop struct {
	reader  *Reader
	cutoffs CutoffSource
	tenants identity.TenantResolver
	clock   clock.Clock
}

// NewShop returns a Shop reading the rules from repo and the batches'
// cutoffs from cutoffs.
func NewShop(repo Repository, cutoffs CutoffSource, tenants identity.TenantResolver, clk clock.Clock) *Shop {
	return &Shop{reader: NewReader(repo), cutoffs: cutoffs, tenants: tenants, clock: clk}
}

// Schedule returns the schedule from..to, both included, at most 92 days
// apart (Settings.Calendar).
func (s *Shop) Schedule(ctx context.Context, from, to clock.Date) (ShopSchedule, error) {
	f := apperr.Fields{}
	f.Check(!to.Before(from), "to_date", "Tanggal akhir tidak boleh sebelum tanggal awal.")
	f.Check(!to.After(from.AddDays(maxCalendarRange)), "to_date", "Paling panjang 92 hari sekali tampil.")
	if err := f.Err(); err != nil {
		return ShopSchedule{}, err
	}
	tenant := s.tenants.TenantID(ctx)
	settings, err := s.reader.Settings(ctx, tenant)
	if err != nil {
		return ShopSchedule{}, fmt.Errorf("read schedule settings: %w", err)
	}
	// A pickup can be produced the day before it (Plan): read one day more.
	closed, err := s.reader.ClosedDates(ctx, tenant, from.AddDays(-1), to)
	if err != nil {
		return ShopSchedule{}, fmt.Errorf("read closed dates %s..%s: %w", from, to, err)
	}
	cutoffs, err := s.cutoffs.BatchCutoffs(ctx, tenant, from.AddDays(-1), to)
	if err != nil {
		return ShopSchedule{}, fmt.Errorf("read batch cutoffs %s..%s: %w", from, to, err)
	}
	now := s.clock.Now()
	return ShopSchedule{
		PickupStart: settings.PickupStart, PickupEnd: settings.PickupEnd, Today: clock.DateOf(now),
		Unavailable: settings.Calendar(now, from, to, closed, cutoffs),
	}, nil
}
