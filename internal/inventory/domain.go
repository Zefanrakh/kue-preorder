// Package inventory keeps the kitchen's stock (docs/architecture.md §9.4,
// §12): lots of each ingredient, an append-only ledger of what moved in and
// out of them, and the checks of what is left. Stock is the sum of the
// ledger; no balance is ever stored. Quantities are whole units of the
// ingredient's base unit (g, ml, pcs).
package inventory

import (
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/catalog"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
)

// LotStatus is what is left of a lot.
type LotStatus string

// Lot statuses.
const (
	LotAvailable LotStatus = "available" // may count as stock (§12)
	LotExhausted LotStatus = "exhausted" // nothing left
	LotDiscarded LotStatus = "discarded" // thrown away after a check
	LotExpired   LotStatus = "expired"   // past its expiry; never counted
)

// Source is where a lot came from.
type Source string

// Lot sources.
const (
	SourceManual      Source = "manual"      // "Belanja masuk" in the PWA
	SourceProcurement Source = "procurement" // M4
	SourceAdjustment  Source = "adjustment"  // a stock count found more than there was
)

// MovementKind is what moved stock in or out of a lot.
type MovementKind string

// Movement kinds.
const (
	MoveReceive MovementKind = "receive"
	MoveConsume MovementKind = "consume" // M3.3
	MoveWaste   MovementKind = "waste"
	MoveAdjust  MovementKind = "adjust"
)

// Lot is one delivery of an ingredient and what is left of it.
type Lot struct {
	ID           uuid.UUID
	IngredientID uuid.UUID
	ReceivedAt   time.Time
	// ExpiresAt is nil when the ingredient's shelf life is unknown.
	ExpiresAt *time.Time
	Status    LotStatus
	Source    Source
	// ProcurementItemID is the order item the lot arrived for; set only for
	// SourceProcurement.
	ProcurementItemID *uuid.UUID
	// BatchDate is the production date the lot was ordered for; set only for
	// SourceProcurement. An ingredient always bought fresh (never) counts
	// for that batch alone (§12).
	BatchDate *clock.Date
	Note      string
	// Balance is the sum of the lot's movements.
	Balance int64
	// LastOKAt is the latest "masih bagus" check; nil without one.
	LastOKAt  *time.Time
	CreatedAt time.Time
}

// CheckValidFor is how long a "masih bagus" check lets a perishable lot
// count (§12).
const CheckValidFor = 24 * time.Hour

// Countable reports whether what is left of l counts as stock for a batch
// made on date, as of now (§12). When in doubt it does not: a shortage on
// the day costs far more than buying a little too much.
//
//   - Only an available lot with something left counts.
//   - A lot that expires before date ends does not count.
//   - A perishable ingredient (confirm) counts only with a "masih bagus"
//     check in the last 24 hours; unchecked means absent.
//   - An ingredient always bought fresh (never) counts only for the batch it
//     was ordered for: what arrived for date counts for date, and for no
//     other day, and like a perishable one only with a "masih bagus" check
//     in the last 24 hours (it counts as checked on arrival). What is left
//     of it, and what was bought without an order, never counts.
func Countable(l Lot, policy catalog.LeftoverPolicy, date clock.Date, now time.Time) bool {
	if l.Status != LotAvailable || l.Balance <= 0 {
		return false
	}
	if l.ExpiresAt != nil && l.ExpiresAt.Before(date.AddDays(1).At(0)) {
		return false
	}
	switch policy {
	case catalog.LeftoverAuto:
		return true
	case catalog.LeftoverConfirm:
		return checked(l, now)
	case catalog.LeftoverNever:
		return l.BatchDate != nil && *l.BatchDate == date && checked(l, now)
	default:
		return false
	}
}

// checked reports whether l had a "masih bagus" check in the 24 hours up to
// now.
func checked(l Lot, now time.Time) bool {
	return l.LastOKAt != nil && !l.LastOKAt.After(now) && now.Sub(*l.LastOKAt) <= CheckValidFor
}

// NeedsCheck reports whether lots of an ingredient with policy count only
// with a recent "masih bagus" check: perishable ones (confirm), and those
// always bought fresh (never), for the batch they were ordered for.
func NeedsCheck(policy catalog.LeftoverPolicy) bool {
	return policy == catalog.LeftoverConfirm || policy == catalog.LeftoverNever
}

// Lapse is when and why a lot stops counting as stock.
type Lapse struct {
	At time.Time
	// Expires is true when the lot is past its expiry by then: it never
	// counts again. False when only its "masih bagus" check is older than 24
	// hours: a new check lets it count again, if it is still good.
	Expires bool
	// FreshOnly is true when the lot of an ingredient always bought fresh
	// (never) was ordered for another day: it never counts for this one. At
	// is then the midnight after the day it was ordered for.
	FreshOnly bool
}

// LapseBy tells whether a lot that counts as stock now stops counting
// before the end of date, when nobody looks at it again (§12, §16): ok is
// true, and the lot bought fresh (never) for another day stops at the end of
// that day; otherwise its expiry if that comes first by then, and otherwise
// the moment its last check runs out (confirm, or never on its own day).
// The day ends as in Countable: a lot counts for date only if it holds until
// midnight after it.
func LapseBy(l Lot, policy catalog.LeftoverPolicy, date clock.Date) (Lapse, bool) {
	end := date.AddDays(1).At(0)
	if policy == catalog.LeftoverNever && (l.BatchDate == nil || *l.BatchDate != date) {
		var at time.Time
		if l.BatchDate != nil {
			at = l.BatchDate.AddDays(1).At(0)
		}
		return Lapse{At: at, FreshOnly: true}, true
	}
	if l.ExpiresAt != nil && l.ExpiresAt.Before(end) {
		return Lapse{At: *l.ExpiresAt, Expires: true}, true
	}
	if !NeedsCheck(policy) || l.LastOKAt == nil {
		return Lapse{}, false
	}
	if lapse := l.LastOKAt.Add(CheckValidFor); lapse.Before(end) {
		return Lapse{At: lapse}, true
	}
	return Lapse{}, false
}

// Count is what a batch may count on of one ingredient (§12).
type Count struct {
	// Shared is stock any batch may count on: the batches share it by date
	// (§11).
	Shared int64
	// Own was bought fresh (never) for the batch and counts for no other: no
	// other batch's claim rests on it.
	Own int64
}

// Total is all the batch may count on.
func (c Count) Total() int64 { return c.Shared + c.Own }

// Usable sums, per ingredient, what the lots may count for a batch made on
// date (§12): shared stock, and what was bought fresh for the batch alone.
// An ingredient without a known policy counts nothing.
func Usable(lots []Lot, policies map[uuid.UUID]catalog.LeftoverPolicy, date clock.Date, now time.Time) map[uuid.UUID]Count {
	out := map[uuid.UUID]Count{}
	for _, l := range lots {
		policy, ok := policies[l.IngredientID]
		if !ok || !Countable(l, policy, date, now) {
			continue
		}
		c := out[l.IngredientID]
		if policy == catalog.LeftoverNever {
			c.Own += l.Balance
		} else {
			c.Shared += l.Balance
		}
		out[l.IngredientID] = c
	}
	return out
}

// DiscardReason is why a lot was thrown away.
type DiscardReason string

// Discard reasons, as the PWA offers them.
const (
	DiscardSmell   DiscardReason = "smell"   // bau
	DiscardMold    DiscardReason = "mold"    // berjamur
	DiscardExpired DiscardReason = "expired" // kedaluwarsa
	DiscardOther   DiscardReason = "other"   // lainnya, with a note
)

// discardLabels name the reasons in the ledger, in Indonesian.
var discardLabels = map[DiscardReason]string{
	DiscardSmell: "bau", DiscardMold: "berjamur", DiscardExpired: "kedaluwarsa", DiscardOther: "lainnya",
}

// maxQty bounds a quantity: 100 tonnes of grams, far beyond any kitchen.
const maxQty = 100_000_000

// maxNote bounds a note or a reason.
const maxNote = 500

// Errors of stock actions, in words the PWA shows as they are.
var (
	ErrLotEmpty = &apperr.PreconditionError{
		Reason:  "lot_empty",
		Message: "Bahan ini sudah habis atau sudah dibuang.",
	}
	ErrLotExpired = &apperr.PreconditionError{
		Reason:  "lot_expired",
		Message: "Bahan ini sudah lewat tanggal kedaluwarsa, jadi tidak dihitung lagi. Pilih Buang kalau sudah dibuang.",
	}
	// ErrKeyReused refuses a key already used for other fields: a client bug,
	// never a retry.
	ErrKeyReused = &apperr.PreconditionError{
		Reason:  "idempotency_key_reused",
		Message: "Data ini berbeda dari kiriman sebelumnya. Muat ulang halaman lalu isi lagi.",
	}
)

// RequestKind is the RPC an idempotency key belongs to.
type RequestKind string

// Request kinds.
const (
	RequestReceive RequestKind = "receive"
	RequestCount   RequestKind = "count"
)

// Request is a ReceiveStock or CountStock as first sent. The PWA's offline
// queue sends it again with the same key on a retry, which then has no
// second effect.
type Request struct {
	Kind RequestKind
	Key  uuid.UUID
	// Body is the request's fields as canonical JSON; a retry must match it.
	Body string
	// ResultID is the new lot for a receive, the ingredient for a count.
	ResultID uuid.UUID
	ActorID  uuid.UUID
	At       time.Time
}
