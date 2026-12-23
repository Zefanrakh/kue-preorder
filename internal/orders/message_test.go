package orders_test

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/orders"
	"github.com/Zefanrakh/kue-preorder/internal/scheduling"
)

// The apology says what moved, why, what happens to the money, and until
// when silence counts as yes: 12 hours from the first time it is asked for.
// Asked again later, the deadline stays.
func TestMoveMessages(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	req := o.later(2, o.pay(t, 49500))
	req.Reason, req.Text = orders.RescheduleOther, "oven kami sedang diperbaiki"
	o.reschedule(t, req)
	o.clock.Advance(3 * time.Hour)

	got, err := o.admin.MoveMessages(t.Context(), []string{strings.ToLower(o.order.Code)})

	if err != nil || len(got) != 1 {
		t.Fatalf("MoveMessages() = %+v, %v", got, err)
	}
	m := got[0]
	want := "Halo Sari, mohon maaf sekali. Pesanan " + o.order.Code + " yang dijadwalkan diambil Rabu, 7 Oktober 2026 pukul 09.00 WIB perlu kami mundurkan ke Jumat, 9 Oktober 2026 pukul 09.00 WIB karena oven kami sedang diperbaiki.\n\n" +
		"Balas pesan ini dengan:\n• SETUJU untuk jadwal baru, atau\n• BATAL untuk membatalkan pesanan. Pembayaran Anda sebesar Rp49.500 kami kembalikan penuh.\n\n" +
		"Kalau tidak ada balasan sampai Selasa, 6 Oktober 2026 pukul 01.00 WIB, kami anggap jadwal baru disetujui. Terima kasih atas pengertiannya."
	if m.Text != want {
		t.Errorf("text =\n%s\nwant\n%s", m.Text, want)
	}
	if !m.RespondBy.Equal(wib(6, 1, 0)) || m.CustomerPhone != "+6281234567890" {
		t.Errorf("respond by %v to %s", m.RespondBy, m.CustomerPhone)
	}
	link, err := url.Parse(m.WhatsAppURL)
	if err != nil || link.Host != "wa.me" || link.Path != "/6281234567890" || link.Query().Get("text") != want || strings.Contains(m.WhatsAppURL, "+") {
		t.Errorf("link = %s", m.WhatsAppURL)
	}
	seen, _ := o.checkout.MyOrder(t.Context(), o.order.Code)
	if seen.Move.RespondBy == nil || !seen.Move.RespondBy.Equal(wib(6, 1, 0)) {
		t.Errorf("the customer sees respond by %v", seen.Move.RespondBy)
	}

	o.clock.Advance(5 * time.Hour)
	again, err := o.admin.MoveMessages(t.Context(), []string{o.order.Code})
	if err != nil || again[0].Text != want || !again[0].RespondBy.Equal(wib(6, 1, 0)) {
		t.Errorf("asked again: %+v, %v; want the same deadline", again, err)
	}
}

// Nothing paid, nothing to give back; the reason is the shop's own words
// when it chose one of the list.
func TestMoveMessages_Unpaid(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	o.reschedule(t, o.later(1, o.order))
	got, err := o.admin.MoveMessages(t.Context(), []string{o.order.Code})
	if err != nil || !strings.Contains(got[0].Text, "karena toko libur.") || !strings.Contains(got[0].Text, "Tidak ada biaya yang dikenakan.") {
		t.Errorf("MoveMessages() = %+v, %v", got, err)
	}
}

// An answered move, or an order never moved, has nothing to ask; then no
// message starts a clock.
func TestMoveMessages_NothingToAsk(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	other := o.also(t, wib(8, 9, 0))
	o.reschedule(t, o.later(2, o.current(t)))
	if _, err := o.admin.MoveMessages(t.Context(), []string{o.order.Code, other.Code}); precondition(err) != "not_waiting" || !strings.Contains(err.Error(), other.Code) {
		t.Errorf("one never moved: error = %v, want not_waiting naming %s", err, other.Code)
	}
	if o.repo.latest[o.order.ID].RespondBy != nil {
		t.Error("a refused request started the clock")
	}
	o.staff.roles = []identity.Role{identity.RoleKitchen}
	if _, err := o.admin.MoveMessages(t.Context(), []string{o.order.Code}); err == nil {
		t.Error("the kitchen asked for a message")
	}
	o.staff.roles = []identity.Role{identity.RoleOwner}
	if _, err := o.checkout.AnswerMove(t.Context(), o.order.Code, true, o.seen(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := o.admin.MoveMessages(t.Context(), []string{o.order.Code}); precondition(err) != "not_waiting" {
		t.Errorf("answered: error = %v, want not_waiting", err)
	}
	if _, err := o.admin.MoveMessages(t.Context(), nil); fieldError(err, "codes") == "" {
		t.Errorf("no codes: error = %v", err)
	}

	// Moved, then cancelled by the owner before anyone answered.
	o.reschedule(t, o.later(2, other))
	if _, err := o.admin.Cancel(t.Context(), other.Code, orders.CancelRequest{Mode: orders.CancelRefund, Reason: "r", RefundReference: "r"}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.admin.MoveMessages(t.Context(), []string{other.Code}); precondition(err) != "not_waiting" {
		t.Errorf("cancelled: error = %v, want not_waiting", err)
	}
}

// Silence until the deadline counts as yes, once, and only for an order
// still going; before it, or with no message sent, nothing happens.
func TestAutomation_AcceptUnanswered(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	o.reschedule(t, o.later(2, o.pay(t, 49500)))
	if n, err := o.auto.AcceptUnanswered(t.Context(), tenant); err != nil || n != 0 {
		t.Errorf("before any message: %d, %v", n, err)
	}
	if _, err := o.admin.MoveMessages(t.Context(), []string{o.order.Code}); err != nil {
		t.Fatal(err)
	}
	o.clock.Advance(scheduling.DefaultSettings().RescheduleAnswerWithin() - time.Minute)
	if n, _ := o.auto.AcceptUnanswered(t.Context(), tenant); n != 0 {
		t.Errorf("a minute early: %d accepted", n)
	}
	o.clock.Advance(time.Minute)

	n, err := o.auto.AcceptUnanswered(t.Context(), tenant)

	if err != nil || n != 1 || o.repo.latest[o.order.ID].Answer != orders.MoveAutoAccepted {
		t.Fatalf("at the deadline: %d, %v", n, err)
	}
	if e := o.lastEvent(); e["answer"] != orders.MoveAutoAccepted || e["automatic"] != true {
		t.Errorf("event = %v", e)
	}
	if n, _ := o.auto.AcceptUnanswered(t.Context(), tenant); n != 0 {
		t.Errorf("swept twice: %d", n)
	}
	if _, err := o.checkout.AnswerMove(t.Context(), o.order.Code, false, o.seen(t)); precondition(err) != "already_answered" {
		t.Errorf("declining after: error = %v", err)
	}
	if got := o.current(t); got.Status != orders.Confirmed {
		t.Errorf("status = %s, want the order going on", got.Status)
	}

	// An order that ended after its message keeps its move unanswered.
	other := o.also(t, wib(14, 9, 0))
	o.reschedule(t, o.later(1, other))
	if _, err := o.admin.MoveMessages(t.Context(), []string{other.Code}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.admin.Cancel(t.Context(), other.Code, orders.CancelRequest{Mode: orders.CancelRefund, Reason: "r", RefundReference: "r"}); err != nil {
		t.Fatal(err)
	}
	o.clock.Advance(scheduling.DefaultSettings().RescheduleAnswerWithin())
	if n, _ := o.auto.AcceptUnanswered(t.Context(), tenant); n != 0 || o.repo.latest[other.ID].Answer != orders.MovePending {
		t.Errorf("an ended order's move was accepted (%d)", n)
	}
}

// The time to answer is the shop's setting (#99): 24 hours from the first
// message here. A later change of the setting leaves a deadline already set
// alone.
func TestMoveMessages_WindowFromSettings(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	o.schedules.settings.RescheduleAnswerHours = 24
	o.reschedule(t, o.later(2, o.pay(t, 49500))) // the balance is due Thursday 19.30
	o.clock.Advance(3 * time.Hour)

	got, err := o.admin.MoveMessages(t.Context(), []string{o.order.Code})

	if err != nil || !got[0].RespondBy.Equal(wib(6, 13, 0)) || !strings.Contains(got[0].Text, "sampai Selasa, 6 Oktober 2026 pukul 13.00 WIB") {
		t.Fatalf("MoveMessages() = %+v, %v; want 24 hours to answer", got, err)
	}
	o.schedules.settings.RescheduleAnswerHours = 1
	again, err := o.admin.MoveMessages(t.Context(), []string{o.order.Code})
	if err != nil || !again[0].RespondBy.Equal(wib(6, 13, 0)) {
		t.Errorf("asked again after the setting changed: %+v, %v; want the first deadline", again, err)
	}
}

// A long time to answer never runs past the new day's production start,
// when cancelling is refused, even for an order paid in full; once that has
// come, nothing is asked any more.
func TestMoveMessages_NotPastProduction(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	o.schedules.settings.RescheduleAnswerHours = 72
	paid := o.pay(t, 99000) // in full
	o.reschedule(t, o.later(2, paid))
	start := paid.ProductionStart.AddDate(0, 0, 2)
	o.clock.Set(start.Add(-20 * time.Hour))

	got, err := o.admin.MoveMessages(t.Context(), []string{o.order.Code})

	if err != nil || !got[0].RespondBy.Equal(start) || !strings.Contains(got[0].Text, scheduling.FormatInstant(start)) {
		t.Fatalf("MoveMessages() = %+v, %v; want the new production start %v", got, err, start)
	}

	late := newOffice(t, identity.RoleOwner)
	late.schedules.settings.RescheduleAnswerHours = 72
	full := late.pay(t, 99000)
	late.reschedule(t, late.later(2, full))
	late.clock.Set(full.ProductionStart.AddDate(0, 0, 2))
	if _, err := late.admin.MoveMessages(t.Context(), []string{late.order.Code}); precondition(err) != "not_waiting" || !strings.Contains(err.Error(), "Produksi") {
		t.Errorf("production due: error = %v, want not_waiting", err)
	}
}

// The deadline is never after the balance is due: a customer who may still
// get everything back has to decide before the DP could be forfeited. With
// the balance overdue, or the cake being made, nothing is asked any more.
func TestMoveMessages_Deadline(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	o.reschedule(t, o.later(2, o.pay(t, 49500))) // the balance is due Thursday 19.30
	o.clock.Set(wib(8, 12, 0))

	got, err := o.admin.MoveMessages(t.Context(), []string{o.order.Code})

	if err != nil || !got[0].RespondBy.Equal(wib(8, 19, 30)) || !strings.Contains(got[0].Text, "sampai Kamis, 8 Oktober 2026 pukul 19.30 WIB") {
		t.Errorf("MoveMessages() = %+v, %v; want the balance deadline", got, err)
	}

	late := newOffice(t, identity.RoleOwner)
	late.reschedule(t, late.later(2, late.pay(t, 49500)))
	late.clock.Set(wib(8, 19, 30))
	if _, err := late.admin.MoveMessages(t.Context(), []string{late.order.Code}); precondition(err) != "not_waiting" {
		t.Errorf("the balance due: error = %v, want not_waiting", err)
	}

	baked := newOffice(t, identity.RoleOwner)
	baked.reschedule(t, baked.later(2, baked.pay(t, 99000)))
	baked.advance(t, orders.InProduction)
	if _, err := baked.admin.MoveMessages(t.Context(), []string{baked.order.Code}); precondition(err) != "not_waiting" || !strings.Contains(err.Error(), "diproduksi") {
		t.Errorf("baked: error = %v, want not_waiting", err)
	}
}

// Asked for once the time to answer is over, before the sweep came, no
// message goes out with a deadline in the past; the stored deadline is the
// whole minute the text shows.
func TestMoveMessages_AfterTheDeadline(t *testing.T) {
	o := newOffice(t, identity.RoleOwner)
	o.reschedule(t, o.later(2, o.pay(t, 99000)))
	o.clock.Advance(30 * time.Second)
	first, err := o.admin.MoveMessages(t.Context(), []string{o.order.Code})
	if err != nil || first[0].RespondBy.Second() != 0 || !first[0].RespondBy.Equal(wib(5, 22, 0)) {
		t.Fatalf("MoveMessages() = %+v, %v; want 22.00 sharp", first, err)
	}
	o.clock.Set(first[0].RespondBy)
	if _, err := o.admin.MoveMessages(t.Context(), []string{o.order.Code}); precondition(err) != "not_waiting" || !strings.Contains(err.Error(), "sudah lewat") {
		t.Errorf("after the deadline: error = %v, want not_waiting", err)
	}
}
