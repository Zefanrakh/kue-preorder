package orders_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/orders"
	"github.com/Zefanrakh/kue-preorder/internal/payments"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
)

// seen is the new pickup time of the order's last move, as its customer sees
// it; a far-off time when it was never moved.
func (o *office) seen(t *testing.T) time.Time {
	t.Helper()
	if m := o.repo.latest[o.order.ID]; m != nil {
		return m.NewPickupAt
	}
	return wib(30, 9, 0)
}

// declined leaves the office's order paid with a DP, moved, and declined.
func (o *office) declined(t *testing.T) orders.Order {
	t.Helper()
	o.reschedule(t, o.later(2, o.pay(t, 49500)))
	got, err := o.admin.RecordAnswer(t.Context(), o.order.Code, false, o.seen(t), "Lewat WhatsApp")
	if err != nil {
		t.Fatalf("RecordAnswer(decline) error = %v", err)
	}
	return got
}

// A customer sees the move and why, and accepts it: only the answer changes.
// Accepting again changes nothing; declining afterwards is refused.
func TestAnswerMove_Accept(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	o.reschedule(t, o.later(2, o.pay(t, 49500)))
	seen, err := o.checkout.MyOrder(t.Context(), o.order.Code)
	if err != nil || seen.Move == nil || seen.Move.Answer != orders.MovePending || seen.Move.ReasonText() != "toko libur" ||
		!seen.Move.OldPickupAt.Equal(wib(7, 9, 0)) || !seen.Move.NewPickupAt.Equal(wib(9, 9, 0)) || seen.Move.RespondBy != nil {
		t.Fatalf("MyOrder() = %+v, %v; want the move waiting for an answer", seen.Move, err)
	}
	events := len(o.repo.events)

	got, err := o.checkout.AnswerMove(t.Context(), o.order.Code, true, o.seen(t))

	if err != nil || got.Status != orders.Confirmed || got.Payment != payments.DPPaid || got.Move.Answer != orders.MoveAccepted || got.Move.AnsweredAt == nil {
		t.Errorf("AnswerMove(accept) = %+v, %v", got, err)
	}
	if n := len(o.repo.events) - events; n != 1 || o.lastEvent()["answer"] != orders.MoveAccepted || o.lastEvent()["by"] != "customer" {
		t.Errorf("%d events, the last %v; want the answer", n, o.lastEvent())
	}
	if _, err := o.checkout.AnswerMove(t.Context(), o.order.Code, true, o.seen(t)); err != nil || len(o.repo.events) != events+1 {
		t.Errorf("accepting again: error = %v, %d events", err, len(o.repo.events)-events)
	}
	if _, err := o.checkout.AnswerMove(t.Context(), o.order.Code, false, o.seen(t)); precondition(err) != "already_answered" {
		t.Errorf("declining after: error = %v, want already_answered", err)
	}
}

// Declining cancels a paid order and owes everything back; its open invoice
// ends, nothing bills the refund, and the owner settles it once, with proof.
func TestAnswerMove_DeclineOwesTheRefund(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	o.reschedule(t, o.later(2, o.pay(t, 49500)))
	if err := o.auto.EnsureBalanceInvoice(t.Context(), tenant, o.order.ID); err != nil {
		t.Fatal(err)
	}
	asked := o.provider.calls()

	got, err := o.checkout.AnswerMove(t.Context(), o.order.Code, false, o.seen(t))

	if err != nil || got.Status != orders.Cancelled || got.Payment != payments.Refunded || got.Move.Answer != orders.MoveDeclined {
		t.Fatalf("AnswerMove(decline) = %+v, %v", got, err)
	}
	owed, ok := payments.OwedRefund(got.Payments)
	if !ok || owed.AmountIDR != -49500 || payments.Paid(got.Payments) != 49500 {
		t.Errorf("payments = %+v, want 49,500 owed back", got.Payments)
	}
	if bs := balances(got.Payments); len(bs) != 1 || bs[0].State != payments.StateExpired {
		t.Errorf("balance invoices = %+v, want the open one ended", bs)
	}
	if o.provider.calls() != asked {
		t.Error("the provider was asked to bill the refund")
	}
	if e := o.lastEvent(); o.repo.events[len(o.repo.events)-1].Type != "order.cancelled" || e["mode"] != "reschedule_declined" || e["refund_idr"] != int64(49500) {
		t.Errorf("last event = %v", e)
	}
	if _, err := o.checkout.AnswerMove(t.Context(), o.order.Code, false, o.seen(t)); err != nil {
		t.Errorf("declining again: error = %v", err)
	}
	if list, err := o.admin.RefundsOwed(t.Context()); err != nil || len(list) != 1 || list[0].Code != o.order.Code || list[0].AmountIDR != 49500 || list[0].CustomerPhone != "+6281234567890" {
		t.Errorf("RefundsOwed() = %+v, %v", list, err)
	}

	if _, err := o.admin.RecordRefund(t.Context(), o.order.Code, orders.RefundRecord{Note: "x"}); fieldError(err, "reference") == "" {
		t.Errorf("no reference: error = %v", err)
	}
	if _, err := o.admin.RecordRefund(t.Context(), o.order.Code, orders.RefundRecord{Reference: "BCA 9", Note: "x", ProofPath: "t/unknown.png"}); fieldError(err, "proof_path") == "" {
		t.Errorf("unknown proof: error = %v", err)
	}
	o.repo.audits = nil
	done, err := o.admin.RecordRefund(t.Context(), o.order.Code, orders.RefundRecord{Reference: " BCA 9 ", Note: "Refund DP", ProofPath: "t/proof.png"})
	if err != nil || payments.Paid(done.Payments) != 0 {
		t.Fatalf("RecordRefund() = %+v, %v; want nothing kept", done.Payments, err)
	}
	if _, ok := payments.OwedRefund(done.Payments); ok {
		t.Error("the refund is still owed")
	}
	last := done.Payments[len(done.Payments)-1]
	if last.Manual == nil || last.Manual.Reference != "BCA 9" || last.Manual.ProofPath != "t/proof.png" || last.PaidAt == nil {
		t.Errorf("refund = %+v, want it paid with its proof", last)
	}
	if len(o.repo.audits) != 1 || o.repo.audits[0].Action != "orders.refund.recorded" || o.repo.audits[0].Reason != "Refund DP" {
		t.Errorf("audits = %+v", o.repo.audits)
	}
	if _, err := o.admin.RecordRefund(t.Context(), o.order.Code, orders.RefundRecord{Reference: "BCA 9", Note: "x"}); precondition(err) != "no_refund_owed" {
		t.Errorf("settling twice: error = %v, want no_refund_owed", err)
	}
}

// An order paid in full gets all of it back; one that paid nothing just ends.
func TestAnswerMove_DeclineByWhatWasPaid(t *testing.T) {
	for name, tt := range map[string]struct {
		paid, owed int64
		want       orders.Status
		event      string
	}{
		"in full": {99000, 99000, orders.Cancelled, "order.cancelled"},
		"nothing": {0, 0, orders.Expired, "order.expired"},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOffice(t, identity.RoleOwner)
			if tt.paid > 0 {
				o.pay(t, tt.paid)
			}
			o.reschedule(t, o.later(2, o.current(t)))

			got, err := o.checkout.AnswerMove(t.Context(), o.order.Code, false, o.seen(t))

			owed, _ := payments.OwedRefund(got.Payments)
			if err != nil || got.Status != tt.want || -owed.AmountIDR != tt.owed {
				t.Errorf("got %s owing %d, %v; want %s owing %d", got.Status, -owed.AmountIDR, err, tt.want, tt.owed)
			}
			if typ := o.repo.events[len(o.repo.events)-1].Type; typ != tt.event {
				t.Errorf("last event = %s, want %s", typ, tt.event)
			}
			for _, p := range got.Payments {
				if p.State == payments.StatePending && p.Kind != payments.KindRefund {
					t.Errorf("invoice still open: %+v", p)
				}
			}
		})
	}
}

func TestAnswerMove_Refusals(t *testing.T) {
	later := func(t *testing.T, o *office) { o.reschedule(t, o.later(2, o.current(t))) }
	tests := map[string]struct {
		prepare func(t *testing.T, o *office)
		accept  bool
		want    string
	}{
		"never moved": {func(*testing.T, *office) {}, true, "nothing_to_answer"},
		"cancelled meanwhile": {func(t *testing.T, o *office) {
			o.pay(t, 49500)
			later(t, o)
			if _, err := o.admin.Cancel(t.Context(), o.order.Code, orders.CancelRequest{Mode: orders.CancelRefund, Reason: "r", RefundReference: "r"}); err != nil {
				t.Fatal(err)
			}
		}, false, "nothing_to_answer"},
		"too late": {func(t *testing.T, o *office) {
			o.pay(t, 49500)
			later(t, o)
			by := o.clock.Now()
			o.repo.latest[o.order.ID].RespondBy = &by
		}, false, "answer_too_late"},
		"already baked": {func(t *testing.T, o *office) {
			o.pay(t, 99000)
			later(t, o)
			o.advance(t, orders.InProduction)
		}, false, "already_in_production"},
		"declined after silence": {func(t *testing.T, o *office) {
			o.pay(t, 49500)
			later(t, o)
			o.repo.latest[o.order.ID].Answer = orders.MoveAutoAccepted
		}, false, "already_answered"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			o := newOffice(t, identity.RoleOwner)
			tt.prepare(t, o)
			before, events := o.current(t), len(o.repo.events)
			_, err := o.checkout.AnswerMove(t.Context(), o.order.Code, tt.accept, o.seen(t))
			if precondition(err) != tt.want {
				t.Errorf("error = %v, want %s", err, tt.want)
			}
			if after := o.current(t); after.Status != before.Status || after.Payment != before.Payment || len(o.repo.events) != events {
				t.Error("a refused answer changed the order")
			}
		})
	}

	// Accepting still works once it is baked, up to the deadline, and after
	// silence already counted as yes.
	o := newOffice(t, identity.RoleOwner)
	o.pay(t, 99000)
	later(t, o)
	o.advance(t, orders.InProduction)
	by := o.clock.Now().Add(time.Second)
	o.repo.latest[o.order.ID].RespondBy = &by
	if _, err := o.checkout.AnswerMove(t.Context(), o.order.Code, true, o.seen(t)); err != nil {
		t.Errorf("accepting a baked order: error = %v", err)
	}
	o.repo.latest[o.order.ID].Answer = orders.MoveAutoAccepted
	if _, err := o.checkout.AnswerMove(t.Context(), o.order.Code, true, o.seen(t)); err != nil {
		t.Errorf("accepting after silence counted: error = %v", err)
	}
}

// Nobody answers for someone else.
func TestAnswerMove_OnlyTheCustomer(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	o.reschedule(t, o.later(2, o.order))
	mine := o.customers.customer.ID
	o.customers.customer.ID[0]++
	if _, err := o.checkout.AnswerMove(t.Context(), o.order.Code, false, o.seen(t)); !errors.Is(err, apperr.ErrNotFound) {
		t.Errorf("another customer: error = %v, want ErrNotFound", err)
	}
	o.customers.customer.ID = mine
	o.customers.anon = true
	if _, err := o.checkout.AnswerMove(t.Context(), o.order.Code, false, o.seen(t)); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Errorf("nobody: error = %v, want ErrUnauthenticated", err)
	}
	if o.repo.latest[o.order.ID].Answer != orders.MovePending {
		t.Error("the move was answered")
	}
}

// What the owner writes down for a customer is audited, with how they said it.
func TestAdmin_RecordAnswer(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	o.reschedule(t, o.later(2, o.pay(t, 49500)))
	if _, err := o.admin.RecordAnswer(t.Context(), o.order.Code, false, o.seen(t), "  "); fieldError(err, "note") == "" {
		t.Errorf("no note: error = %v", err)
	}
	o.repo.audits = nil

	got, err := o.admin.RecordAnswer(t.Context(), o.order.Code, false, o.seen(t), " Bilang batal di WhatsApp ")

	if err != nil || got.Status != orders.Cancelled {
		t.Fatalf("RecordAnswer() = %+v, %v", got, err)
	}
	if len(o.repo.audits) != 1 || o.repo.audits[0].Action != "orders.reschedule.answered" || o.repo.audits[0].Reason != "Bilang batal di WhatsApp" {
		t.Errorf("audits = %+v", o.repo.audits)
	}
	if _, err := o.admin.RecordAnswer(t.Context(), o.order.Code, false, o.seen(t), "lagi"); err != nil || len(o.repo.audits) != 1 {
		t.Errorf("the same answer again: error = %v, %d audits", err, len(o.repo.audits))
	}
}

// An answer names the day it is about: moved again since, it changes nothing,
// and without the day it is refused.
func TestAnswerMove_MovedAgainSince(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	o.reschedule(t, o.later(2, o.pay(t, 49500)))
	seen := o.seen(t)
	o.reschedule(t, o.later(1, o.current(t)))

	if _, err := o.checkout.AnswerMove(t.Context(), o.order.Code, true, seen); precondition(err) != "order_changed" {
		t.Errorf("an answer about the earlier day: error = %v, want order_changed", err)
	}
	if _, err := o.admin.RecordAnswer(t.Context(), o.order.Code, false, seen, "WA"); precondition(err) != "order_changed" {
		t.Errorf("the owner, about the earlier day: error = %v, want order_changed", err)
	}
	if _, err := o.checkout.AnswerMove(t.Context(), o.order.Code, true, time.Time{}); fieldError(err, "new_pickup_at") == "" {
		t.Errorf("no day: error = %v", err)
	}
	if o.repo.latest[o.order.ID].Answer != orders.MovePending {
		t.Error("the move was answered")
	}
	if _, err := o.checkout.AnswerMove(t.Context(), o.order.Code, true, o.seen(t)); err != nil {
		t.Errorf("about the day it is now: error = %v", err)
	}
}
