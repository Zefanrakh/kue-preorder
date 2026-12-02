package scheduling_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
	"github.com/Zefanrakh/kue-preorder/internal/scheduling"
)

// A week around Monday 5 October, 10.00, with the defaults (shopping 12
// hours before production, pickup 09.00 to 17.00).
func TestCalendar_Week(t *testing.T) {
	closed := map[clock.Date]string{date(8): "Hari Raya"}
	// The 7th already has a batch whose shopping closes in 20 minutes.
	cutoffs := map[clock.Date]time.Time{date(7): wib(5, 10, 20)}

	got := scheduling.DefaultSettings().Calendar(monday10, date(3), date(9), closed, cutoffs)

	want := []scheduling.Unavailable{
		{Date: date(3), Reason: scheduling.UnavailableOrdersClosed, Label: "Tanggal sudah lewat"},
		{Date: date(4), Reason: scheduling.UnavailableOrdersClosed, Label: "Tanggal sudah lewat"},
		// Today: a 17.00 pickup would shop by 04.59, already past.
		{Date: date(5), Reason: scheduling.UnavailableOrdersClosed, Label: "Pesanan untuk tanggal ini sudah ditutup"},
		{Date: date(7), Reason: scheduling.UnavailableOrdersClosed, Label: "Pesanan untuk tanggal ini sudah ditutup"},
		{Date: date(8), Reason: scheduling.UnavailableClosed, Label: "Hari Raya"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Calendar() = %+v\nwant         %+v", got, want)
	}
}

func TestCalendar_Boundaries(t *testing.T) {
	noBuffer := scheduling.DefaultSettings()
	noBuffer.ShoppingBufferHours = 0
	sixHours := scheduling.DefaultSettings()
	sixHours.ShoppingBufferHours = 6
	for _, tc := range []struct {
		name     string
		settings scheduling.Settings
		now      time.Time // zero: Monday 10.00
		day      clock.Date
		cutoffs  map[clock.Date]time.Time
		want     scheduling.UnavailableReason // empty: open
	}{
		{"batch shopping closes in exactly 30 minutes", scheduling.DefaultSettings(), time.Time{}, date(7), map[clock.Date]time.Time{date(7): wib(5, 10, 30)}, ""},
		{"batch shopping closes in 29 minutes", scheduling.DefaultSettings(), time.Time{}, date(7), map[clock.Date]time.Time{date(7): wib(5, 10, 29)}, scheduling.UnavailableOrdersClosed},
		{"another day's batch does not matter", scheduling.DefaultSettings(), time.Time{}, date(7), map[clock.Date]time.Time{date(6): wib(5, 10, 0)}, ""},
		{"today, shopping right before production", noBuffer, time.Time{}, date(5), nil, ""},
		{"today, a 17.00 pickup made in a minute shops by 10.59", sixHours, time.Time{}, date(5), nil, ""},
		{"today, half an hour too late for that", sixHours, wib(5, 10, 30), date(5), nil, scheduling.UnavailableOrdersClosed},
		{"today after the pickup hours", noBuffer, wib(5, 17, 1), date(5), nil, scheduling.UnavailableOrdersClosed},
		{"365 days ahead, before 10.00 is still in reach", scheduling.DefaultSettings(), time.Time{}, clock.Date{Year: 2027, Month: time.October, Day: 5}, nil, ""},
		{"365 days ahead to the minute: a 09.00 pickup is in reach", scheduling.DefaultSettings(), wib(5, 9, 0), clock.Date{Year: 2027, Month: time.October, Day: 5}, nil, ""},
		// Plan reads 17.00.30 as 17.00, whose cutoff 04.59.30 is 30 minutes
		// after now; 17.00.00 alone would close the day a minute early.
		{"seconds into the last pickup minute still count", scheduling.DefaultSettings(), wib(6, 4, 29).Add(30 * time.Second), date(6), nil, ""},
		{"past even the end of the last pickup minute", scheduling.DefaultSettings(), wib(6, 4, 30), date(6), nil, scheduling.UnavailableOrdersClosed},
		{"366 days ahead", scheduling.DefaultSettings(), time.Time{}, clock.Date{Year: 2027, Month: time.October, Day: 6}, nil, scheduling.UnavailableTooFar},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := tc.now
			if now.IsZero() {
				now = monday10
			}

			got := tc.settings.Calendar(now, tc.day, tc.day, nil, tc.cutoffs)

			switch {
			case tc.want == "" && len(got) != 0:
				t.Errorf("Calendar() = %+v, want the day open", got)
			case tc.want != "" && (len(got) != 1 || got[0].Reason != tc.want || got[0].Date != tc.day || got[0].Label == ""):
				t.Errorf("Calendar() = %+v, want %s with a label", got, tc.want)
			}
		})
	}
}

// What the calendar dims agrees with checkout (AC-4): a day listed is
// refused by Plan for any cart at any pickup time that day, and a day not
// listed takes an order of one item with a minute's production and no
// notice at some time that day. Pickup hours start at 04.00 or later, so
// production always starts on the pickup day (see Settings.Calendar).
func TestProperty_CalendarAgreesWithPlan(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		start := rapid.IntRange(4*60, 22*60).Draw(t, "start")
		s := scheduling.Settings{
			ShoppingBufferHours: rapid.Int32Range(0, 168).Draw(t, "buffer"),
			PickupStart:         scheduling.TimeOfDay(start),
			PickupEnd:           scheduling.TimeOfDay(rapid.IntRange(start+1, 24*60-1).Draw(t, "end")),
		}
		now := monday10.Add(time.Duration(rapid.Int64Range(0, 30*24*3600).Draw(t, "now")) * time.Second)
		base := clock.DateOf(now)
		switch rapid.IntRange(0, 2).Draw(t, "around") {
		case 1: // the end of the 365 days ahead
			base = clock.DateOf(now.Add(365 * 24 * time.Hour))
		case 2: // up to 2 hours before shopping closes for the last pickup of a day
			now = base.At(int(s.PickupEnd)).Add(-time.Duration(s.ShoppingBufferHours)*time.Hour - time.Duration(rapid.IntRange(0, 2*3600).Draw(t, "before"))*time.Second)
		}
		from := base.AddDays(-rapid.IntRange(0, 3).Draw(t, "from"))
		to := base.AddDays(rapid.IntRange(0, 5).Draw(t, "to"))
		closed := map[clock.Date]string{}
		cutoffs := map[clock.Date]time.Time{}
		for d := from.AddDays(-1); !d.After(to); d = d.AddDays(1) {
			if rapid.IntRange(0, 4).Draw(t, "closed") == 0 {
				closed[d] = "Libur"
			}
			if rapid.Bool().Draw(t, "has batch") {
				cutoffs[d] = now.Add(time.Duration(rapid.Int64Range(-600, 7*24*60).Draw(t, "cutoff")) * time.Minute)
			}
		}

		listed := map[clock.Date]scheduling.Unavailable{}
		var last clock.Date
		for i, u := range s.Calendar(now, from, to, closed, cutoffs) {
			if u.Date.Before(from) || u.Date.After(to) || (i > 0 && !u.Date.After(last)) || u.Label == "" {
				t.Fatalf("Calendar() listed %+v out of range, out of order, or without a label", u)
			}
			_, isClosed := closed[u.Date]
			if isClosed != (u.Reason == scheduling.UnavailableClosed) {
				t.Fatalf("%s listed as %s, closed = %t", u.Date, u.Reason, isClosed)
			}
			listed[u.Date], last = u, u.Date
		}

		for d := from; !d.After(to); d = d.AddDays(1) {
			if _, ok := listed[d]; ok {
				if takesAnOrder(s, now, d, closed, cutoffs) {
					t.Fatalf("%s is listed as %+v, but Plan takes one quick item some time that day", d, listed[d])
				}
				for range 5 {
					var items []scheduling.Item
					for range rapid.IntRange(1, 3).Draw(t, "items") {
						items = append(items, scheduling.Item{
							ProductionMinutes: rapid.Int32Range(1, 240).Draw(t, "production"),
							MinNoticeHours:    rapid.Int32Range(0, 48).Draw(t, "notice"),
						})
					}
					// Up to the last millisecond of the last pickup minute, which Plan still reads as that minute.
					at := d.At(start).Add(time.Duration(rapid.Int64Range(0, int64(s.PickupEnd-s.PickupStart+1)*60_000-1).Draw(t, "at")) * time.Millisecond)
					if _, err := s.Plan(planRequest(now, at, items, closed, cutoffs)); err == nil {
						t.Fatalf("%s is listed as %+v, but Plan takes %+v at %s", d, listed[d], items, at)
					}
				}
				continue
			}
			if !takesAnOrder(s, now, d, closed, cutoffs) {
				t.Fatalf("%s is not listed, but Plan takes no order of one quick item any time that day", d)
			}
		}
	})
}

func planRequest(now, at time.Time, items []scheduling.Item, closed map[clock.Date]string, cutoffs map[clock.Date]time.Time) scheduling.Request {
	return scheduling.Request{Now: now, PickupAt: at, Items: items, Closed: closed, BatchCutoffs: cutoffs, DPValidFor: 30 * time.Minute}
}

// takesAnOrder searches the day minute by minute, from the end of the
// pickup hours, for a time Plan takes one item of a minute's production
// with no notice. Plan reads a time to the minute, so each minute is tried
// at its last moment, where the cutoff is latest; so is the 365-day limit,
// which can fall inside a minute.
func takesAnOrder(s scheduling.Settings, now time.Time, d clock.Date, closed map[clock.Date]string, cutoffs map[clock.Date]time.Time) bool {
	quick := []scheduling.Item{{ProductionMinutes: 1}}
	times := []time.Time{now.Add(365 * 24 * time.Hour)}
	for m := int(s.PickupEnd); m >= int(s.PickupStart); m-- {
		times = append(times, d.At(m+1).Add(-time.Nanosecond))
	}
	for _, at := range times {
		if at.Before(d.At(int(s.PickupStart))) || !at.Before(d.At(int(s.PickupEnd)+1)) {
			continue
		}
		_, err := s.Plan(planRequest(now, at, quick, closed, cutoffs))
		var r *scheduling.Rejection
		switch {
		case err == nil:
			return true
		case !errors.As(err, &r):
			panic(err)
		}
	}
	return false
}
