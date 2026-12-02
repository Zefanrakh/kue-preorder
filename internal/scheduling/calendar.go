package scheduling

import (
	"time"

	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
)

// UnavailableReason is why no order can be picked up on a day.
type UnavailableReason string

// Why a day takes no order, whatever the cart.
const (
	// UnavailableClosed: the shop is closed that day (closed_dates).
	UnavailableClosed UnavailableReason = "closed"
	// UnavailableOrdersClosed: the day has passed, or shopping for it has
	// closed.
	UnavailableOrdersClosed UnavailableReason = "orders_closed"
	// UnavailableTooFar: the day is more than 365 days ahead.
	UnavailableTooFar UnavailableReason = "too_far"
)

// Unavailable is a day no order can be picked up on, with a label for the
// customer in Indonesian.
type Unavailable struct {
	Date   clock.Date
	Reason UnavailableReason
	Label  string
}

// Calendar returns the days from..to that take no order whatever the cart,
// in date order, for the storefront's calendar to dim before a cart is
// known (docs/screens.md B3, §15).
//
// It asks Plan itself about the cart that fits best: one item of a minute's
// production and no notice, picked up as late as the day allows. A day Plan
// refuses for that cart it refuses for every cart and every pickup time, so
// a day listed is never one checkout would take; a day not listed takes
// that cart. What a real cart needs on top (its notice, its production
// time) stays QuoteOrder's. closed and cutoffs hold the closed dates and
// batch cutoffs of from-1..to.
//
// That holds while every production starts on its pickup day, which pickup
// hours from 04.00 on guarantee (production takes at most 240 minutes).
// With earlier hours a long production starts the day before, under that
// day's batch, and a day listed because its own shopping closed may still
// take such a cart; QuoteOrder remains the judge.
func (s Settings) Calendar(now time.Time, from, to clock.Date, closed map[clock.Date]string, cutoffs map[clock.Date]time.Time) []Unavailable {
	today := clock.DateOf(now)
	var out []Unavailable
	for d := from; !d.After(to); d = d.AddDays(1) {
		if u, ok := s.unavailable(now, today, d, closed, cutoffs); ok {
			out = append(out, u)
		}
	}
	return out
}

func (s Settings) unavailable(now time.Time, today, d clock.Date, closed map[clock.Date]string, cutoffs map[clock.Date]time.Time) (Unavailable, bool) {
	if reason, ok := closed[d]; ok {
		return Unavailable{Date: d, Reason: UnavailableClosed, Label: reason}, true
	}
	// The later the pickup, the later its shopping cutoff and the more
	// notice it leaves; past 365 days ahead Plan refuses it. Plan reads a
	// pickup's time to the minute, so the last moment it takes is the end of
	// the PickupEnd minute, such as 17.00.59.999999999.
	latest := d.At(int(s.PickupEnd) + 1).Add(-time.Nanosecond)
	if limit := now.Add(maxAdvance); limit.Before(latest) {
		latest = limit
	}
	if latest.Before(d.At(int(s.PickupStart))) {
		return Unavailable{Date: d, Reason: UnavailableTooFar, Label: "Paling jauh 365 hari ke depan"}, true
	}
	_, err := s.Plan(Request{
		Now: now, PickupAt: latest, Items: []Item{{ProductionMinutes: 1}},
		Closed: closed, BatchCutoffs: cutoffs, DPValidFor: minPaymentWindow,
	})
	if err == nil {
		return Unavailable{}, false
	}
	// Too soon, or shopping closed: the cart that fits best is refused, so
	// every cart is.
	label := "Pesanan untuk tanggal ini sudah ditutup"
	if d.Before(today) {
		label = "Tanggal sudah lewat"
	}
	return Unavailable{Date: d, Reason: UnavailableOrdersClosed, Label: label}, true
}
