package orders

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/scheduling"
)

// MoveMessage is the apology a customer gets for a move (§16): the text of
// template jadwal_ulang (docs/whatsapp-templates.md), and a link that opens it
// in WhatsApp for the shop to send until the Cloud API sends it itself.
type MoveMessage struct {
	Code, CustomerName, CustomerPhone string
	Text, WhatsAppURL                 string
	// RespondBy is when silence counts as accepted.
	RespondBy time.Time
}

// notWaiting refuses a message for an order whose move is answered, or
// that was never moved: there is nothing to ask.
func notWaiting(code string) error {
	return &apperr.PreconditionError{
		Reason:  "not_waiting",
		Message: "Pesanan " + code + " tidak punya jadwal ulang yang menunggu jawaban.",
	}
}

// MoveMessages returns the apology for the last move of each order, by its
// code. The first message for a move starts the customer's
// RescheduleAnswerWithin to answer; asked again, it keeps that deadline, so
// the same words go out however often the owner taps. An order whose move
// has an answer, or that was never moved, refuses them all. Owner only, like
// the move.
func (a *Admin) MoveMessages(ctx context.Context, codes []string) ([]MoveMessage, error) {
	p, err := a.authorize(ctx, owners)
	if err != nil {
		return nil, err
	}
	f := apperr.Fields{}
	codes = checkCodes(f, "codes", codes)
	if err := f.Err(); err != nil {
		return nil, err
	}
	now := a.clock.Now()
	out := make([]MoveMessage, 0, len(codes))
	err = a.tx.Tx(ctx, func(ctx context.Context) error {
		list, err := readOrders(ctx, "codes", p.TenantID, codes, a.repo.LockByCode)
		if err != nil {
			return err
		}
		// Every order is checked before any clock starts.
		moves := make([]OrderMove, len(list))
		for i, o := range list {
			m, err := a.repo.LatestMove(ctx, p.TenantID, o.ID)
			if err != nil {
				return err
			}
			if m == nil || m.Answer != MovePending || o.Status.Terminal() {
				return notWaiting(o.Code)
			}
			moves[i] = *m
		}
		for i, o := range list {
			m := moves[i]
			by, ok, err := a.repo.Notify(ctx, p.TenantID, m.ID, now, now.Add(RescheduleAnswerWithin))
			if err != nil {
				return err
			}
			if !ok {
				return notWaiting(o.Code) // the sweep took it meanwhile
			}
			paid, err := a.paid(ctx, p.TenantID, o.ID)
			if err != nil {
				return err
			}
			text := moveText(o, m, paid, by)
			out = append(out, MoveMessage{
				Code: o.Code, CustomerName: o.CustomerName, CustomerPhone: o.CustomerPhone,
				Text: text, WhatsAppURL: whatsAppLink(o.CustomerPhone, text), RespondBy: by,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// moveText is template jadwal_ulang filled in for o: keep the two in step
// (docs/whatsapp-templates.md).
func moveText(o Order, m OrderMove, paid int64, respondBy time.Time) string {
	money := "Tidak ada biaya yang dikenakan."
	if paid > 0 {
		money = "Pembayaran Anda sebesar " + formatIDR(paid) + " kami kembalikan penuh."
	}
	return fmt.Sprintf(`Halo %s, mohon maaf sekali. Pesanan %s yang dijadwalkan diambil %s perlu kami mundurkan ke %s karena %s.

Balas pesan ini dengan:
• SETUJU untuk jadwal baru, atau
• BATAL untuk membatalkan pesanan. %s

Kalau tidak ada balasan sampai %s, kami anggap jadwal baru disetujui. Terima kasih atas pengertiannya.`,
		o.CustomerName, o.Code, scheduling.FormatInstant(m.OldPickupAt), scheduling.FormatInstant(m.NewPickupAt),
		m.ReasonText(), money, scheduling.FormatInstant(respondBy))
}

// whatsAppLink opens a chat with phone, an E.164 number, with text typed in.
func whatsAppLink(phone, text string) string {
	return "https://wa.me/" + strings.TrimPrefix(phone, "+") + "?text=" + strings.ReplaceAll(url.QueryEscape(text), "+", "%20")
}

// AcceptUnanswered counts the moves nobody answered by their deadline as
// accepted (§16), up to sweepLimit at a time, and returns how many. An order
// that ended meanwhile is left as it is.
func (a *Automation) AcceptUnanswered(ctx context.Context, tenant uuid.UUID) (int, error) {
	now := a.clock.Now()
	var ids []uuid.UUID
	err := a.tx.Tx(ctx, func(ctx context.Context) error {
		var err error
		live := []Status{AwaitingDP, Confirmed, InProduction, Ready, OutForDelivery}
		if ids, err = a.repo.AcceptUnanswered(ctx, tenant, now, live, sweepLimit); err != nil {
			return err
		}
		for _, id := range ids {
			o, err := a.repo.Get(ctx, tenant, id)
			if err != nil {
				return err
			}
			if err := a.repo.Publish(ctx, orderEvent(tenant, o, "order.reschedule_answered", now, map[string]any{
				"answer": MoveAutoAccepted, "by": "automatic", "automatic": true,
			})); err != nil {
				return err
			}
		}
		return nil
	})
	return len(ids), err
}
