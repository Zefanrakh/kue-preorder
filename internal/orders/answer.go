package orders

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/payments"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/audit"
)

// refundsLimit bounds one listing of refunds owed.
const refundsLimit = 200

// declined is the mode of the events of an order its customer gave up
// because the shop moved it.
const declined = "reschedule_declined"

// Errors of answering a move, in words to show as they are.
var (
	ErrNothingToAnswer = &apperr.PreconditionError{
		Reason:  "nothing_to_answer",
		Message: "Tidak ada jadwal ulang yang menunggu jawaban untuk pesanan ini.",
	}
	ErrAlreadyAnswered = &apperr.PreconditionError{
		Reason:  "already_answered",
		Message: "Jadwal ulang ini sudah dijawab. Hubungi toko kalau perlu mengubahnya.",
	}
	ErrAnswerTooLate = &apperr.PreconditionError{
		Reason:  "answer_too_late",
		Message: "Batas waktu menjawab sudah lewat, jadi jadwal baru dianggap disetujui. Hubungi toko kalau perlu mengubahnya.",
	}
	ErrAlreadyMade = &apperr.PreconditionError{
		Reason:  "already_in_production",
		Message: "Pesanan ini sudah diproduksi, jadi tidak bisa dibatalkan lagi. Hubungi toko.",
	}
	ErrNoRefundOwed = &apperr.PreconditionError{
		Reason:  "no_refund_owed",
		Message: "Tidak ada refund yang harus ditransfer untuk pesanan ini.",
	}
)

// answerer applies a customer's answer to a move (§16), whether they gave it
// themselves or the owner wrote it down.
type answerer struct {
	repo   Repository
	ledger Ledger
}

// answer records accept for the last move of o, whose row the caller holds,
// if it is the move the customer saw: the one to pickup seen. The shop may
// have moved the order again since; then nothing changes (ErrOrderChanged).
// Accepting changes nothing else. Declining ends the order: one waiting for
// its DP expires, and a confirmed one is cancelled with everything paid owed
// back (ADR 0004), which it returns. The same answer again changes nothing
// and returns false.
func (a answerer) answer(ctx context.Context, tenant uuid.UUID, o Order, accept bool, seen time.Time, by string, now time.Time) (bool, int64, error) {
	m, err := a.repo.LatestMove(ctx, tenant, o.ID)
	if err != nil {
		return false, 0, err
	}
	want := MoveDeclined
	if accept {
		want = MoveAccepted
	}
	switch {
	case m == nil:
		return false, 0, ErrNothingToAnswer
	case !m.NewPickupAt.Equal(seen):
		return false, 0, ErrOrderChanged
	case m.Answer == want || (accept && m.Answer == MoveAutoAccepted):
		return false, 0, nil
	case m.Answer != MovePending:
		return false, 0, ErrAlreadyAnswered
	case o.Status.Terminal():
		return false, 0, ErrNothingToAnswer // cancelled or expired meanwhile
	case m.RespondBy != nil && !now.Before(*m.RespondBy):
		return false, 0, ErrAnswerTooLate
	case !accept && o.Status != AwaitingDP && o.Status != Confirmed:
		return false, 0, ErrAlreadyMade
	}
	if ok, err := a.repo.Answer(ctx, tenant, m.ID, want, now); err != nil || !ok {
		if err == nil {
			err = ErrAlreadyAnswered // the sweep took it between the two
		}
		return false, 0, err
	}
	if err := a.repo.Publish(ctx, orderEvent(tenant, o, "order.reschedule_answered", now, map[string]any{"answer": want, "by": by})); err != nil || accept {
		return true, 0, err
	}
	refund, err := a.end(ctx, tenant, o, now)
	return true, refund, err
}

// end ends an order its customer gave up, and returns what it owes back.
func (a answerer) end(ctx context.Context, tenant uuid.UUID, o Order, now time.Time) (int64, error) {
	ps, err := a.ledger.OrderPayments(ctx, tenant, o.ID)
	if err != nil {
		return 0, err
	}
	to, pay, typ, refund := Expired, o.Payment, "order.expired", int64(0)
	if o.Status == Confirmed {
		if pay, err = payments.Close(o.Payment, payments.Refunded); err != nil {
			return 0, err
		}
		to, typ, refund = Cancelled, "order.cancelled", payments.Paid(ps)
	}
	if err := Transition(State{Status: o.Status, Payment: pay, Fulfillment: o.Fulfillment}, to); err != nil {
		return 0, err
	}
	if err := a.repo.SetStatus(ctx, tenant, o.ID, to, pay, now); err != nil {
		return 0, err
	}
	if _, err := a.ledger.ExpirePending(ctx, tenant, o.ID, now); err != nil {
		return 0, err
	}
	if refund > 0 {
		if err := a.ledger.OweRefund(ctx, tenant, o.ID, refund, now); err != nil {
			return 0, err
		}
	}
	return refund, a.repo.Publish(ctx, orderEvent(tenant, o, typ, now, map[string]any{"mode": declined, "payment_status": pay, "refund_idr": refund}))
}

// AnswerMove records the caller's answer to the shop moving their order to
// another day (§16): accept it, or give the order up and get everything back.
// An order of someone else is apperr.ErrNotFound. The same answer again
// changes nothing. seen is the new pickup time the customer answers about.
func (c *Checkout) AnswerMove(ctx context.Context, code string, accept bool, seen time.Time) (Order, error) {
	p, err := c.customers.Principal(ctx)
	if err != nil {
		return Order{}, err
	}
	if err := checkSeen(seen); err != nil {
		return Order{}, err
	}
	code, ok := normalizeCode(code)
	if p.CustomerID == nil || !ok {
		return Order{}, apperr.ErrNotFound
	}
	mine, err := c.repo.FindCustomerOrder(ctx, p.TenantID, *p.CustomerID, code)
	if err != nil {
		return Order{}, err
	}
	err = c.tx.Tx(ctx, func(ctx context.Context) error {
		o, err := c.repo.LockByID(ctx, p.TenantID, mine.ID)
		if err != nil {
			return err
		}
		_, _, err = answerer{c.repo, c.ledger}.answer(ctx, p.TenantID, o, accept, seen, "customer", c.clock.Now())
		return err
	})
	if err != nil {
		return Order{}, err
	}
	return c.load(ctx, p.TenantID, mine.ID)
}

// RecordAnswer records an answer the customer gave the shop, such as on
// WhatsApp. note says how, for the audit entry. Owner only, with a
// second factor: a declined move is money to give back. seen is the new pickup time the customer answered
// about.
func (a *Admin) RecordAnswer(ctx context.Context, code string, accept bool, seen time.Time, note string) (Order, error) {
	p, err := identity.Authorize(ctx, a.principals, identity.ModuleReschedules, identity.ActionRecordAnswer)
	if err != nil {
		return Order{}, err
	}
	note = strings.TrimSpace(note)
	v := apperr.Fields{}
	checkReason(v, "note", note, "Tulis bagaimana pelanggan menjawab, misalnya lewat WhatsApp.")
	if err := apperr.Join(v.Err(), checkSeen(seen)); err != nil {
		return Order{}, err
	}
	now := a.clock.Now()
	err = a.tx.Tx(ctx, func(ctx context.Context) error {
		o, err := a.lock(ctx, p.TenantID, code)
		if err != nil {
			return err
		}
		changed, refund, err := answerer{a.repo, a.ledger}.answer(ctx, p.TenantID, o, accept, seen, "shop", now)
		if err != nil || !changed {
			return err
		}
		return a.repo.Audit(ctx, audit.Entry{
			TenantID: p.TenantID, ActorID: p.AuthUserID, Action: "orders.reschedule.answered",
			Entity: "order", EntityID: o.ID, Reason: note, At: now,
			Before: map[string]any{"status": o.Status, "payment_status": o.Payment},
			After:  map[string]any{"accepted": accept, "new_pickup_at": seen, "refund_owed_idr": refund},
		})
	})
	if err != nil {
		return Order{}, err
	}
	return a.load(ctx, p.TenantID, code)
}

// checkSeen asks for the new pickup time a customer answered about.
func checkSeen(seen time.Time) error {
	if seen.IsZero() {
		return &apperr.ValidationError{Fields: map[string]string{"new_pickup_at": "Muat ulang halaman lalu coba lagi."}}
	}
	return nil
}

// OwedRefund is money the shop has to transfer back to a customer.
type OwedRefund struct {
	Code, CustomerName, CustomerPhone string
	AmountIDR                         int64
	Since                             time.Time
}

// RefundsOwed lists the refunds not transferred yet, oldest first. Owner only.
func (a *Admin) RefundsOwed(ctx context.Context) ([]OwedRefund, error) {
	p, err := identity.Authorize(ctx, a.principals, identity.ModuleRefunds, identity.ActionRead)
	if err != nil {
		return nil, err
	}
	ps, err := a.ledger.RefundsOwed(ctx, p.TenantID, refundsLimit)
	if err != nil {
		return nil, err
	}
	out := make([]OwedRefund, len(ps))
	for i, r := range ps {
		o, err := a.repo.Get(ctx, p.TenantID, r.OrderID)
		if err != nil {
			return nil, err
		}
		out[i] = OwedRefund{Code: o.Code, CustomerName: o.CustomerName, CustomerPhone: o.CustomerPhone, AmountIDR: -r.AmountIDR, Since: r.CreatedAt}
	}
	return out, nil
}

// RefundRecord is the transfer that returned a refund owed.
type RefundRecord struct {
	// Reference is the transfer's reference number.
	Reference string
	// Note is the audit entry's reason.
	Note string
	// ProofPath is an optional photo, uploaded first as a payment proof.
	ProofPath string
}

// RecordRefund records that the owner has transferred the refund an order is
// owed. Audited. Owner only.
func (a *Admin) RecordRefund(ctx context.Context, code string, in RefundRecord) (Order, error) {
	p, err := identity.Authorize(ctx, a.principals, identity.ModuleRefunds, identity.ActionRecord)
	if err != nil {
		return Order{}, err
	}
	in.Reference, in.Note, in.ProofPath = strings.TrimSpace(in.Reference), strings.TrimSpace(in.Note), strings.TrimSpace(in.ProofPath)
	v := apperr.Fields{}
	checkReference(v, "reference", in.Reference, "Isi nomor referensi transfer pengembalian dana.")
	checkReason(v, "note", in.Note, "Isi catatan refund.")
	if err := v.Err(); err != nil {
		return Order{}, err
	}
	now := a.clock.Now()
	err = a.tx.Tx(ctx, func(ctx context.Context) error {
		o, err := a.lock(ctx, p.TenantID, code)
		if err != nil {
			return err
		}
		// In the transaction that writes it: the upload stays held, so the
		// photo cleanup cannot delete it meanwhile (#96).
		if err := a.checkProof(ctx, p.TenantID, in.ProofPath); err != nil {
			return err
		}
		ps, err := a.ledger.OrderPayments(ctx, p.TenantID, o.ID)
		if err != nil {
			return err
		}
		owed, ok := payments.OwedRefund(ps)
		if !ok {
			return ErrNoRefundOwed
		}
		proof := payments.ManualProof{Reference: in.Reference, Note: in.Note, RecordedBy: p.AuthUserID, ProofPath: in.ProofPath}
		if err := a.ledger.SettleRefund(ctx, p.TenantID, owed.ID, proof, now); err != nil {
			return err
		}
		if err := a.repo.Audit(ctx, audit.Entry{
			TenantID: p.TenantID, ActorID: p.AuthUserID, Action: "orders.refund.recorded",
			Entity: "order", EntityID: o.ID, Reason: in.Note, At: now,
			Before: map[string]any{"refund_owed_idr": -owed.AmountIDR},
			After: map[string]any{
				"refund_owed_idr": 0, "payment_id": owed.ID, "refunded_idr": -owed.AmountIDR, "reference": in.Reference, "proof_path": in.ProofPath,
			},
		}); err != nil {
			return err
		}
		return a.publish(ctx, p.TenantID, o, "order.refunded", now, map[string]any{"payment_id": owed.ID, "amount_idr": -owed.AmountIDR, "manual": true})
	})
	if err != nil {
		return Order{}, err
	}
	return a.load(ctx, p.TenantID, code)
}
