package orders

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/catalog"
	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/payments"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/audit"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
	"github.com/Zefanrakh/kue-preorder/internal/scheduling"
)

const (
	// maxRescheduled bounds the orders one action moves.
	maxRescheduled = 100
	// maxShiftDays bounds how far one action moves them.
	maxShiftDays = 60
	// maxReasonText bounds the reason the customer reads.
	maxReasonText = 300
	// maxNamedProblems bounds the orders a refusal names.
	maxNamedProblems = 5
)

// RescheduleReason is why the shop moves orders.
type RescheduleReason string

// Why the shop moves orders (§16). The owner may add words of their own,
// and must for RescheduleOther.
const (
	RescheduleShopClosed  RescheduleReason = "shop_closed"
	RescheduleIngredients RescheduleReason = "ingredients"
	RescheduleEquipment   RescheduleReason = "equipment"
	RescheduleIllness     RescheduleReason = "illness"
	RescheduleOther       RescheduleReason = "other"
)

// rescheduleReasons are the reasons in the words a customer reads.
var rescheduleReasons = map[RescheduleReason]string{
	RescheduleShopClosed:  "toko libur",
	RescheduleIngredients: "bahan belum tersedia",
	RescheduleEquipment:   "alat produksi kami bermasalah",
	RescheduleIllness:     "pembuat kue kami sedang sakit",
	RescheduleOther:       "",
}

// Move is where orders go: some days later, or all to one date. Exactly one
// is set. Every order keeps its time of day.
type Move struct {
	ShiftDays int32
	NewDate   *clock.Date
}

func (m Move) check(f apperr.Fields) {
	switch {
	case m.NewDate != nil:
		f.Check(m.ShiftDays == 0, "move", "Pilih mundur beberapa hari atau tanggal baru, bukan keduanya.")
	default:
		f.Check(m.ShiftDays >= 1 && m.ShiftDays <= maxShiftDays, "move", "Pilih mundur 1 sampai 60 hari, atau tanggal baru.")
	}
}

// days returns how many days m moves an order picked up at pickup.
func (m Move) days(pickup time.Time) int {
	if m.NewDate == nil {
		return int(m.ShiftDays)
	}
	// Midnight to midnight in Jakarta, which has no daylight saving time.
	return int(m.NewDate.At(0).Sub(clock.DateOf(pickup).At(0)) / (24 * time.Hour))
}

// shift returns how much later m picks o up: whole days.
func (m Move) shift(o Order) time.Duration {
	return time.Duration(m.days(o.PickupAt)) * 24 * time.Hour
}

// RescheduleProblem is why an order cannot move: a stable reason for the
// CMS and a message to show as it is.
type RescheduleProblem struct {
	Reason  string
	Message string
}

// RescheduledOrder is an order and where a move takes it.
type RescheduledOrder struct {
	ID, CustomerID                       uuid.UUID
	Code, CustomerName, CustomerPhone    string
	Status                               Status
	OldPickupAt, NewPickupAt             time.Time
	OldProductionDate, NewProductionDate clock.Date
	// PaidIDR is what the customer has paid, and gets back if they decline.
	PaidIDR int64
	// Problem is set when the order cannot move there.
	Problem *RescheduleProblem
}

// BatchChange counts the orders in production that leave and join a batch.
type BatchChange struct {
	Date             clock.Date
	Leaving, Joining int32
}

// ReschedulePreview is what a move would do; nothing is stored.
type ReschedulePreview struct {
	// Orders are by their present pickup time.
	Orders []RescheduledOrder
	// Batches and the totals count the orders without a problem. Batches
	// are by date.
	Batches   []BatchChange
	Customers int32
	PaidIDR   int64
	// Perishables warn of what the batches the orders leave count on that
	// may not last until their new day; they never stop the move.
	Perishables []PerishableRisk
}

// BatchMove is orders in production leaving the batch of From for days up
// to To.
type BatchMove struct {
	From, To clock.Date
}

// PerishableReason is why a perishable ingredient a batch counts on may not
// last until the day its orders move to (§16).
type PerishableReason string

// Why a perishable ingredient may not last, from the surest loss to the
// least sure (§12).
const (
	// PerishableExpires: stock past its expiry by the end of that day; it
	// never counts again.
	PerishableExpires PerishableReason = "expires"
	// PerishableCheckLapses: stock whose "masih bagus" check is over 24
	// hours old by then; it counts again only after a new check.
	PerishableCheckLapses PerishableReason = "check_lapses"
	// PerishableOrdered: goods ordered for the batch that have not arrived.
	PerishableOrdered PerishableReason = "ordered"
	// PerishableFreshOnly: goods that arrived for the batch of an ingredient
	// always bought fresh (leftover policy never); they count for no other
	// day.
	PerishableFreshOnly PerishableReason = "fresh_only"
)

// PerishableRisk is a perishable ingredient the batch of BatchDate counts
// on, from stock or bought for it, that may not last until
// NewProductionDate, the latest day its leaving orders move to (§16).
type PerishableRisk struct {
	BatchDate, NewProductionDate clock.Date
	IngredientID                 uuid.UUID
	Name                         string
	BaseUnit                     catalog.BaseUnit
	// Qty is the batch's, not only the leaving orders' share: that would
	// need the recipes worked out for the orders that stay. Every batch is
	// weighed against the same lots, so it is not to be added up across
	// batches.
	Qty    int64
	Reason PerishableReason
	// StopsAt is when it stops counting: the earliest expiry, or the
	// earliest check running out, among the lots behind Qty. Nil for goods
	// ordered or bought fresh.
	StopsAt *time.Time
}

// Perishables tells what the batches orders leave count on that may not
// last until their new day (§16); aggregation.Perishables implements it.
type Perishables interface {
	// PerishablesAtRisk returns the risks of each move, by batch date, then
	// ingredient name, then reason.
	PerishablesAtRisk(ctx context.Context, tenantID uuid.UUID, moves []BatchMove) ([]PerishableRisk, error)
}

// RescheduleItem is an order to move and the pickup time the owner saw, so a
// move made meanwhile is not repeated on top of it.
type RescheduleItem struct {
	Code     string
	PickupAt time.Time
}

// RescheduleRequest moves orders.
type RescheduleRequest struct {
	// IdempotencyKey makes a repeated request move nothing twice.
	IdempotencyKey uuid.UUID
	Items          []RescheduleItem
	Move           Move
	Reason         RescheduleReason
	// Text is the reason in the owner's words; it replaces the reason's own.
	Text string
}

// RescheduleRecord is a move as it is stored.
type RescheduleRecord struct {
	ID, IdempotencyKey uuid.UUID
	Request            string // canonical JSON
	Move               Move
	Reason             RescheduleReason
	Text               string
	By                 uuid.UUID
	At                 time.Time
}

// Schedule is when an order is picked up, made, shopped for, and paid.
type Schedule struct {
	PickupAt, ProductionStart      time.Time
	ProductionDate                 clock.Date
	ShoppingCutoffAt, BalanceDueAt time.Time
}

var (
	// ErrOrderChanged refuses to move an order that moved since the owner
	// looked at it.
	ErrOrderChanged = &apperr.PreconditionError{
		Reason:  "order_changed",
		Message: "Jadwal salah satu pesanan sudah berubah. Lihat pratinjaunya lagi.",
	}
	// ErrRescheduleKeyReused refuses a key already used for another move: a
	// client bug, or a form kept open after it was sent.
	ErrRescheduleKeyReused = &apperr.PreconditionError{
		Reason:  "idempotency_key_reused",
		Message: "Permintaan ini sudah pernah dikirim dengan isi lain. Muat ulang halaman lalu coba lagi.",
	}
)

// PreviewReschedule says what moving the orders with those codes would do,
// and which of them cannot move (§16). It stores nothing. Owner only.
func (a *Admin) PreviewReschedule(ctx context.Context, codes []string, move Move) (ReschedulePreview, error) {
	p, err := identity.Authorize(ctx, a.principals, identity.ModuleReschedules, identity.ActionRead)
	if err != nil {
		return ReschedulePreview{}, err
	}
	f := apperr.Fields{}
	codes = checkCodes(f, "codes", codes)
	move.check(f)
	if err := f.Err(); err != nil {
		return ReschedulePreview{}, err
	}
	list, err := readOrders(ctx, "codes", p.TenantID, codes, a.repo.GetByCode)
	if err != nil {
		return ReschedulePreview{}, err
	}
	moved, _, err := a.planMoves(ctx, p.TenantID, list, move)
	if err != nil {
		return ReschedulePreview{}, err
	}
	out := preview(moved)
	if moves := batchMoves(moved); len(moves) > 0 {
		if out.Perishables, err = a.perishables.PerishablesAtRisk(ctx, p.TenantID, moves); err != nil {
			return ReschedulePreview{}, err
		}
	}
	return out, nil
}

// batchMoves returns, by date, the batches the orders that can move leave,
// each with the latest day they move to: what lasts until then lasts for
// all of them.
func batchMoves(moved []RescheduledOrder) []BatchMove {
	to := map[clock.Date]clock.Date{}
	for _, m := range moved {
		if m.Problem != nil || !m.Status.CountsForProduction() {
			continue
		}
		if d, ok := to[m.OldProductionDate]; !ok || m.NewProductionDate.After(d) {
			to[m.OldProductionDate] = m.NewProductionDate
		}
	}
	out := make([]BatchMove, 0, len(to))
	for from, d := range to {
		out = append(out, BatchMove{From: from, To: d})
	}
	slices.SortFunc(out, func(x, y BatchMove) int { return x.From.Compare(y.From) })
	return out
}

func preview(moved []RescheduledOrder) ReschedulePreview {
	out := ReschedulePreview{Orders: moved, Batches: []BatchChange{}, Perishables: []PerishableRisk{}}
	customers := map[uuid.UUID]bool{}
	batches := map[clock.Date]*BatchChange{}
	batch := func(d clock.Date) *BatchChange {
		if batches[d] == nil {
			batches[d] = &BatchChange{Date: d}
		}
		return batches[d]
	}
	for _, m := range moved {
		if m.Problem != nil {
			continue
		}
		customers[m.CustomerID] = true
		out.PaidIDR += m.PaidIDR
		if m.Status.CountsForProduction() {
			batch(m.OldProductionDate).Leaving++
			batch(m.NewProductionDate).Joining++
		}
	}
	for _, b := range batches {
		out.Batches = append(out.Batches, *b)
	}
	slices.SortFunc(out.Batches, func(x, y BatchChange) int { return x.Date.Compare(y.Date) })
	out.Customers = int32(len(customers)) //nolint:gosec // at most maxRescheduled
	return out
}

// Reschedule moves orders to a later day (§16): all of them or none, in one
// transaction with their rows locked. Each order's pickup, production, and
// shopping cutoff move, and its balance deadline keeps the distance to
// production that checkout locked. The open balance invoice ends with the old
// deadline in it; the worker bills the balance again with the new one. The
// customer's answer is asked for with each move, and each move is audited and
// published, so both batches are computed again.
//
// Sent twice with one idempotency key, it moves once and answers what it did,
// with the orders' status and payments as they are by then.
// Owner only, with a second factor.
func (a *Admin) Reschedule(ctx context.Context, req RescheduleRequest) ([]RescheduledOrder, error) {
	p, err := identity.Authorize(ctx, a.principals, identity.ModuleReschedules, identity.ActionCreate)
	if err != nil {
		return nil, err
	}
	seen, err := req.normalize()
	if err != nil {
		return nil, err
	}
	canonical, err := req.canonical(seen)
	if err != nil {
		return nil, err
	}
	rec := RescheduleRecord{
		ID: uuid.New(), IdempotencyKey: req.IdempotencyKey, Request: canonical, Move: req.Move,
		Reason: req.Reason, Text: req.Text, By: p.AuthUserID, At: a.clock.Now(),
	}
	var moved []RescheduledOrder
	err = a.tx.Tx(ctx, func(ctx context.Context) error {
		fresh, err := a.repo.AddReschedule(ctx, p.TenantID, rec)
		if err != nil {
			return err
		}
		if !fresh {
			moved, err = a.repeated(ctx, p.TenantID, rec)
			return err
		}
		// In the order of their codes, so two moves of the same orders take
		// turns and never wait for each other.
		list, err := readOrders(ctx, "orders", p.TenantID, sortedKeys(seen), a.repo.LockByCode)
		if err != nil {
			return err
		}
		for _, o := range list {
			if !o.PickupAt.Equal(seen[o.Code]) {
				return ErrOrderChanged
			}
		}
		var schedules map[uuid.UUID]Schedule
		moved, schedules, err = a.planMoves(ctx, p.TenantID, list, req.Move)
		if err != nil {
			return err
		}
		if err := refuseProblems(moved); err != nil {
			return err
		}
		byID := make(map[uuid.UUID]RescheduledOrder, len(moved))
		for _, m := range moved {
			byID[m.ID] = m
		}
		for _, o := range list {
			if err := a.move(ctx, p.TenantID, rec, o, byID[o.ID], schedules[o.ID]); err != nil {
				return fmt.Errorf("move order %s: %w", o.Code, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return moved, nil
}

// move stores one order's new schedule with everything that follows from it.
func (a *Admin) move(ctx context.Context, tenant uuid.UUID, rec RescheduleRecord, o Order, m RescheduledOrder, s Schedule) error {
	if err := a.repo.MoveOrder(ctx, tenant, rec, m, s); err != nil {
		return err
	}
	if o.Status == Confirmed {
		// Its balance invoice closes at the old deadline. The DP invoice of an
		// order still waiting keeps its deadline, and stays.
		if _, err := a.ledger.ExpirePending(ctx, tenant, o.ID, rec.At); err != nil {
			return err
		}
	}
	if err := a.repo.Audit(ctx, audit.Entry{
		TenantID: tenant, ActorID: rec.By, Action: "orders.order.rescheduled",
		Entity: "order", EntityID: o.ID, Reason: rec.reasonText(), At: rec.At,
		Before: scheduleAudit(Schedule{
			PickupAt: o.PickupAt, ProductionStart: o.ProductionStart, ProductionDate: o.ProductionDate,
			ShoppingCutoffAt: o.ShoppingCutoffAt, BalanceDueAt: o.BalanceDueAt,
		}, nil),
		After: scheduleAudit(s, map[string]any{"request_id": rec.ID, "reason_code": rec.Reason}),
	}); err != nil {
		return err
	}
	from := o.ProductionDate
	o.ProductionDate = s.ProductionDate
	return a.publish(ctx, tenant, o, "order.rescheduled", rec.At, map[string]any{
		"request_id": rec.ID, "from_production_date": from.String(), "old_pickup_at": o.PickupAt, "pickup_at": s.PickupAt,
		"counts_for_production": o.Status.CountsForProduction(), "by": rec.By,
	})
}

func scheduleAudit(s Schedule, extra map[string]any) map[string]any {
	out := map[string]any{
		"pickup_at": s.PickupAt, "production_date": s.ProductionDate.String(),
		"shopping_cutoff_at": s.ShoppingCutoffAt, "balance_due_at": s.BalanceDueAt,
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// reasonText is the reason in the words the customer reads.
func (r RescheduleRecord) reasonText() string {
	return cmp.Or(r.Text, rescheduleReasons[r.Reason])
}

// MoveAnswer is what a customer said to a move (§16).
type MoveAnswer string

// Answers to a move. An order moved again before its customer answered has
// its earlier move superseded.
const (
	MovePending      MoveAnswer = "pending"
	MoveAccepted     MoveAnswer = "accepted"
	MoveDeclined     MoveAnswer = "declined"
	MoveAutoAccepted MoveAnswer = "auto_accepted" // no answer in time
)

// OrderMove is the shop moving one order to another day, and the answer.
type OrderMove struct {
	ID                       uuid.UUID
	OldPickupAt, NewPickupAt time.Time
	Reason                   RescheduleReason
	Text                     string // the owner's words
	Answer                   MoveAnswer
	// RespondBy is when silence counts as accepted; nil until the customer
	// has been told.
	RespondBy  *time.Time
	AnsweredAt *time.Time
}

// ReasonText is why the order moved, in the words the customer reads.
func (m OrderMove) ReasonText() string {
	return cmp.Or(m.Text, rescheduleReasons[m.Reason])
}

// repeated answers a request whose key was used before with what it did.
func (a *Admin) repeated(ctx context.Context, tenant uuid.UUID, rec RescheduleRecord) ([]RescheduledOrder, error) {
	request, moved, err := a.repo.FindReschedule(ctx, tenant, rec.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	if request != rec.Request {
		return nil, ErrRescheduleKeyReused
	}
	for i := range moved {
		if moved[i].PaidIDR, err = a.paid(ctx, tenant, moved[i].ID); err != nil {
			return nil, err
		}
	}
	return moved, nil
}

func (a *Admin) paid(ctx context.Context, tenant, order uuid.UUID) (int64, error) {
	ps, err := a.ledger.OrderPayments(ctx, tenant, order)
	if err != nil {
		return 0, err
	}
	return payments.Paid(ps), nil
}

// planMoves works out where move takes every order, by present pickup time,
// and the schedule of those that can move.
func (a *Admin) planMoves(ctx context.Context, tenant uuid.UUID, list []Order, move Move) ([]RescheduledOrder, map[uuid.UUID]Schedule, error) {
	rules, err := a.rules(ctx, tenant, list, move)
	if err != nil {
		return nil, nil, err
	}
	moved := make([]RescheduledOrder, len(list))
	schedules, problems, err := rules.planAll(ctx, list, move)
	if err != nil {
		return nil, nil, err
	}
	for i, o := range list {
		paid, err := a.paid(ctx, tenant, o.ID)
		if err != nil {
			return nil, nil, err
		}
		shift := move.shift(o)
		moved[i] = RescheduledOrder{
			ID: o.ID, CustomerID: o.CustomerID, Code: o.Code, CustomerName: o.CustomerName, CustomerPhone: o.CustomerPhone,
			Status: o.Status, OldPickupAt: o.PickupAt, NewPickupAt: o.PickupAt.Add(shift),
			OldProductionDate: o.ProductionDate, NewProductionDate: clock.DateOf(o.ProductionStart.Add(shift)), PaidIDR: paid,
			Problem: problems[o.ID],
		}
	}
	slices.SortFunc(moved, func(x, y RescheduledOrder) int {
		return cmp.Or(x.OldPickupAt.Compare(y.OldPickupAt), cmp.Compare(x.Code, y.Code))
	})
	return moved, schedules, nil
}

// moveRules are the shop's rules for the days orders move to.
type moveRules struct {
	now      time.Time
	settings scheduling.Settings
	closed   map[clock.Date]string
	// cutoffs returns the batch cutoffs without the orders in leaving.
	cutoffs func(ctx context.Context, leaving []uuid.UUID) (map[clock.Date]time.Time, error)
}

func (a *Admin) rules(ctx context.Context, tenant uuid.UUID, list []Order, move Move) (moveRules, error) {
	var from, to clock.Date
	for i, o := range list {
		d := clock.DateOf(o.PickupAt).AddDays(move.days(o.PickupAt))
		if i == 0 || d.Before(from) {
			from = d
		}
		if i == 0 || d.After(to) {
			to = d
		}
	}
	from = from.AddDays(-1) // production may start the day before the pickup
	r := moveRules{now: a.clock.Now()}
	var err error
	if r.settings, err = a.schedules.Settings(ctx, tenant); err != nil {
		return moveRules{}, err
	}
	if r.closed, err = a.schedules.ClosedDates(ctx, tenant, from, to); err != nil {
		return moveRules{}, err
	}
	r.cutoffs = func(ctx context.Context, leaving []uuid.UUID) (map[clock.Date]time.Time, error) {
		return a.repo.BatchCutoffs(ctx, tenant, from, to, committed(), leaving...)
	}
	return r, nil
}

// planAll plans every order. Orders moving in the same action leave their
// day: its shopping no longer waits for them, and did not close for the ones
// arriving. One that cannot move stays, and holds its day's cutoff after all,
// which may stop another; so it plans again until nobody else has to stay.
func (r moveRules) planAll(ctx context.Context, list []Order, move Move) (map[uuid.UUID]Schedule, map[uuid.UUID]*RescheduleProblem, error) {
	problems := map[uuid.UUID]*RescheduleProblem{}
	for {
		leaving := make([]uuid.UUID, 0, len(list))
		for _, o := range list {
			if problems[o.ID] == nil {
				leaving = append(leaving, o.ID)
			}
		}
		cutoffs, err := r.cutoffs(ctx, leaving)
		if err != nil {
			return nil, nil, err
		}
		schedules := make(map[uuid.UUID]Schedule, len(leaving))
		for _, o := range list {
			if problems[o.ID] != nil {
				continue
			}
			s, problem, err := r.plan(o, o.PickupAt.Add(move.shift(o)), cutoffs)
			if err != nil {
				return nil, nil, fmt.Errorf("plan order %s: %w", o.Code, err)
			}
			if problem != nil {
				problems[o.ID] = problem
				continue
			}
			schedules[o.ID] = s
		}
		if len(schedules) == len(leaving) {
			return schedules, problems, nil
		}
	}
}

// plan returns o's schedule when it is picked up at to, or why it cannot be.
// The shop asks, not the customer, so the notice its items need at checkout
// does not apply; every other rule of §15 does.
func (r moveRules) plan(o Order, to time.Time, cutoffs map[clock.Date]time.Time) (Schedule, *RescheduleProblem, error) {
	if o.Status != AwaitingDP && o.Status != Confirmed {
		return Schedule{}, &RescheduleProblem{"not_movable", fmt.Sprintf("Pesanan berstatus %s tidak bisa dijadwal ulang.", statusLabels[o.Status])}, nil
	}
	if !clock.DateOf(to).After(clock.DateOf(o.PickupAt)) {
		return Schedule{}, &RescheduleProblem{"not_later", "Tanggal baru harus setelah tanggal ambil yang sekarang."}, nil
	}
	req := scheduling.Request{
		Now: r.now, PickupAt: to, Closed: r.closed, BatchCutoffs: cutoffs, DPValidFor: 30 * time.Minute,
	}
	for _, it := range o.Items {
		req.Items = append(req.Items, scheduling.Item{ProductionMinutes: it.ProductionMinutes})
	}
	p, err := r.settings.Plan(req)
	var rejection *scheduling.Rejection
	if errors.As(err, &rejection) {
		return Schedule{}, &RescheduleProblem{problemReason(rejection.Reason), rejection.Message}, nil
	}
	if err != nil {
		return Schedule{}, nil, err
	}
	if o.Status == AwaitingDP && p.Cutoff.Before(o.DPDueAt) {
		// The customer was promised until then to pay the DP.
		return Schedule{}, &RescheduleProblem{"cutoff_passed", "Belanja untuk tanggal itu ditutup sebelum tenggat DP pesanan ini."}, nil
	}
	// As checkout locked it, whatever the payment policy says by now.
	balanceDue := p.ProductionStart.Add(o.BalanceDueAt.Sub(o.ProductionStart))
	if o.Payment == payments.DPPaid && !balanceDue.After(r.now) {
		// Overdue for a day or more, with the worker that ends such orders down: moved,
		// it would still be overdue, and forfeited for it.
		return Schedule{}, &RescheduleProblem{"balance_overdue", "Tenggat pelunasan pesanan ini tetap sudah lewat di jadwal baru. Pilih tanggal yang lebih lambat."}, nil
	}
	return Schedule{
		PickupAt: p.PickupAt, ProductionStart: p.ProductionStart, ProductionDate: p.ProductionDate,
		ShoppingCutoffAt: p.Cutoff, BalanceDueAt: balanceDue,
	}, nil, nil
}

// problemReason names a scheduling rejection for the CMS.
func problemReason(err error) string {
	switch {
	case errors.Is(err, scheduling.ErrClosed):
		return "closed"
	case errors.Is(err, scheduling.ErrCutoffPassed):
		return "cutoff_passed"
	case errors.Is(err, scheduling.ErrOutsideWindow):
		return "outside_window"
	case errors.Is(err, scheduling.ErrTooFar):
		return "too_far"
	case errors.Is(err, scheduling.ErrFull):
		return "full"
	default:
		return "too_soon"
	}
}

// refuseProblems refuses a move some orders cannot make, naming them.
func refuseProblems(moved []RescheduledOrder) error {
	var named []string
	n := 0
	for _, m := range moved {
		if m.Problem == nil {
			continue
		}
		if n++; n <= maxNamedProblems {
			named = append(named, m.Code+": "+m.Problem.Message)
		}
	}
	if n == 0 {
		return nil
	}
	message := fmt.Sprintf("%d pesanan tidak bisa dipindah. %s", n, strings.Join(named, " "))
	if n > maxNamedProblems {
		message += fmt.Sprintf(" Dan %d lainnya.", n-maxNamedProblems)
	}
	return &apperr.PreconditionError{Reason: "cannot_reschedule", Message: message}
}

// normalize checks r and returns the pickup time the owner saw of each
// order, by its code.
func (r *RescheduleRequest) normalize() (map[string]time.Time, error) {
	r.Text = strings.TrimSpace(r.Text)
	f := apperr.Fields{}
	f.Check(r.IdempotencyKey != uuid.Nil, "idempotency_key", "Muat ulang halaman lalu coba lagi.")
	codes := make([]string, len(r.Items))
	for i, it := range r.Items {
		codes[i] = it.Code
		f.Check(!it.PickupAt.IsZero(), "orders", "Muat ulang halaman lalu coba lagi.")
	}
	codes = checkCodes(f, "orders", codes)
	r.Move.check(f)
	_, known := rescheduleReasons[r.Reason]
	f.Check(known, "reason", "Pilih alasan jadwal ulang.")
	f.Check(r.Reason != RescheduleOther || r.Text != "", "reason_text", "Tulis alasannya; pelanggan akan membacanya.")
	f.Check(utf8.RuneCountInString(r.Text) <= maxReasonText, "reason_text", "Alasan paling panjang 300 karakter.")
	// It goes into a WhatsApp template variable, which takes one line.
	f.Check(!strings.ContainsAny(r.Text, "\n\r\t") && !strings.Contains(r.Text, "    "), "reason_text", "Tulis alasannya dalam satu baris.")
	if err := f.Err(); err != nil {
		return nil, err
	}
	seen := make(map[string]time.Time, len(codes))
	for i, c := range codes {
		seen[c] = r.Items[i].PickupAt
	}
	return seen, nil
}

// canonical writes r the same way however the client ordered its orders, to
// tell a repeated request from another one with the same key.
func (r *RescheduleRequest) canonical(seen map[string]time.Time) (string, error) {
	type item struct {
		Code     string    `json:"code"`
		PickupAt time.Time `json:"pickup_at"`
	}
	items := make([]item, 0, len(seen))
	for _, c := range sortedKeys(seen) {
		items = append(items, item{c, seen[c].UTC()})
	}
	var date string
	if r.Move.NewDate != nil {
		date = r.Move.NewDate.String()
	}
	b, err := json.Marshal(struct {
		Orders    []item           `json:"orders"`
		ShiftDays int32            `json:"shift_days,omitempty"`
		NewDate   string           `json:"new_date,omitempty"`
		Reason    RescheduleReason `json:"reason"`
		Text      string           `json:"text,omitempty"`
	}{items, r.Move.ShiftDays, date, r.Reason, r.Text})
	return string(b), err
}

// checkCodes returns codes as they are stored, checked on field.
func checkCodes(f apperr.Fields, field string, codes []string) []string {
	f.Check(len(codes) > 0, field, "Pilih minimal satu pesanan.")
	f.Check(len(codes) <= maxRescheduled, field, "Paling banyak 100 pesanan sekali jalan.")
	out := make([]string, len(codes))
	seen := make(map[string]bool, len(codes))
	for i, c := range codes {
		code, ok := normalizeCode(c)
		f.Check(ok, field, "Kode pesanan tidak valid.")
		f.Check(!seen[code], field, "Ada pesanan yang dipilih dua kali.")
		out[i], seen[code] = code, true
	}
	return out
}

// readOrders reads the orders with those codes, refusing on field the first
// that does not exist.
func readOrders(ctx context.Context, field string, tenant uuid.UUID, codes []string, read func(context.Context, uuid.UUID, string) (Order, error)) ([]Order, error) {
	out := make([]Order, len(codes))
	for i, c := range codes {
		o, err := read(ctx, tenant, c)
		if errors.Is(err, apperr.ErrNotFound) {
			return nil, &apperr.ValidationError{Fields: map[string]string{field: "Pesanan " + c + " tidak ditemukan."}}
		}
		if err != nil {
			return nil, err
		}
		out[i] = o
	}
	return out, nil
}

func sortedKeys(m map[string]time.Time) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
