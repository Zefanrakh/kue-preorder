package orders

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/catalog"
	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/payments"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/audit"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
	"github.com/Zefanrakh/kue-preorder/internal/platform/outbox"
	"github.com/Zefanrakh/kue-preorder/internal/scheduling"
)

// Catalog is what checkout reads from the catalog; catalog.Reader implements it.
type Catalog interface {
	Variants(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID) ([]catalog.VariantSummary, error)
	IngredientCosts(ctx context.Context, tenantID uuid.UUID, variantIDs []uuid.UUID) (map[uuid.UUID]catalog.IngredientCost, error)
}

// Schedules is what checkout reads from scheduling; scheduling.Reader implements it.
type Schedules interface {
	Settings(ctx context.Context, tenantID uuid.UUID) (scheduling.Settings, error)
	ClosedDates(ctx context.Context, tenantID uuid.UUID, from, to clock.Date) (map[clock.Date]string, error)
}

// Policies is what checkout reads from payments; payments.Reader implements it.
type Policies interface {
	Policy(ctx context.Context, tenantID uuid.UUID) (payments.Policy, error)
	FeeRules(ctx context.Context, tenantID uuid.UUID) (map[payments.Method]payments.FeeRule, error)
}

// Customers is what checkout needs from identity; identity.Service implements it.
type Customers interface {
	Principals
	EnsureCustomer(ctx context.Context, in identity.CustomerInput, at time.Time) (identity.Customer, error)
}

// Ledger is what orders needs from the payment ledger; payments.Ledger
// implements it. It works in the caller's transaction.
type Ledger interface {
	AddPending(ctx context.Context, tenantID uuid.UUID, p payments.Payment, at time.Time) error
	AddManual(ctx context.Context, tenantID uuid.UUID, p payments.Payment, at time.Time) error
	AttachInvoice(ctx context.Context, tenantID, paymentID uuid.UUID, inv payments.Invoice, at time.Time) error
	OrderPayments(ctx context.Context, tenantID, orderID uuid.UUID) ([]payments.Payment, error)
	OweRefund(ctx context.Context, tenantID, orderID uuid.UUID, amountIDR int64, at time.Time) error
	SettleRefund(ctx context.Context, tenantID, paymentID uuid.UUID, proof payments.ManualProof, at time.Time) error
	RefundsOwed(ctx context.Context, tenantID uuid.UUID, limit int32) ([]payments.Payment, error)
	ExpirePending(ctx context.Context, tenantID, orderID uuid.UUID, at time.Time) (int64, error)
}

// Transactor runs a unit of work across modules in one transaction;
// *db.DB implements it (platform/db.Tx).
type Transactor interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
}

// Repository is the persistence port of orders. It works in the caller's
// transaction when there is one.
type Repository interface {
	// BatchCutoffs returns, for each production date from..to with orders
	// in any of statuses, the earliest shopping cutoff among them. The
	// orders in except do not count.
	BatchCutoffs(ctx context.Context, tenantID uuid.UUID, from, to clock.Date, statuses []Status, except ...uuid.UUID) (map[clock.Date]time.Time, error)
	// LockCustomer serializes one customer's checkouts until the
	// transaction ends.
	LockCustomer(ctx context.Context, customerID uuid.UUID) error
	// FindByIdempotencyKey returns apperr.ErrNotFound when the customer
	// never used key.
	FindByIdempotencyKey(ctx context.Context, tenantID, customerID, key uuid.UUID) (uuid.UUID, error)
	CountByStatus(ctx context.Context, tenantID, customerID uuid.UUID, status Status) (int, error)
	// Insert stores an order, its items, and its order.placed outbox event.
	// It returns false, storing nothing, when o.Code is already taken.
	Insert(ctx context.Context, tenantID uuid.UUID, o Order, idempotencyKey uuid.UUID, at time.Time) (bool, error)
	// Get and FindCustomerOrder return the order with its items but not its
	// payments, or apperr.ErrNotFound.
	Get(ctx context.Context, tenantID, id uuid.UUID) (Order, error)
	FindCustomerOrder(ctx context.Context, tenantID, customerID uuid.UUID, code string) (Order, error)
	// ListCustomerOrders returns a customer's orders, newest first.
	ListCustomerOrders(ctx context.Context, tenantID, customerID uuid.UUID, limit int32) ([]Summary, error)
	// ActiveOrderDays counts, for each day from..to, the orders in statuses
	// produced or picked up that day.
	ActiveOrderDays(ctx context.Context, tenantID uuid.UUID, from, to clock.Date, statuses []Status) (map[clock.Date]int, error)

	// LockByID returns the order with its items and holds its row until the
	// transaction ends, or apperr.ErrNotFound.
	LockByID(ctx context.Context, tenantID, id uuid.UUID) (Order, error)
	// CommittedItems returns the variants and summed quantities of the
	// orders produced on date in any of statuses with any of pays.
	CommittedItems(ctx context.Context, tenantID uuid.UUID, date clock.Date, statuses []Status, pays []payments.Status) ([]CommittedItem, error)
	// PastDPDue and PastBalanceDue return up to limit orders in status s
	// with payment status p whose DP or balance deadline is at or before
	// before, oldest deadline first.
	PastDPDue(ctx context.Context, tenantID uuid.UUID, s Status, p payments.Status, before time.Time, limit int32) ([]uuid.UUID, error)
	PastBalanceDue(ctx context.Context, tenantID uuid.UUID, s Status, p payments.Status, before time.Time, limit int32) ([]uuid.UUID, error)

	// LockByCode returns the order with that code and holds its row until
	// the transaction ends; GetByCode reads it without a lock. Both return
	// it with its items but not its payments, or apperr.ErrNotFound.
	LockByCode(ctx context.Context, tenantID uuid.UUID, code string) (Order, error)
	GetByCode(ctx context.Context, tenantID uuid.UUID, code string) (Order, error)
	// SetStatus stores an order's status and payment status.
	SetStatus(ctx context.Context, tenantID, id uuid.UUID, s Status, p payments.Status, at time.Time) error
	// ListStaff returns the orders matching f, by pickup time.
	ListStaff(ctx context.Context, tenantID uuid.UUID, f StaffFilter, limit int32) ([]StaffSummary, error)

	// AddReschedule records a move of orders. It returns false, storing
	// nothing, when its idempotency key was used before.
	AddReschedule(ctx context.Context, tenantID uuid.UUID, r RescheduleRecord) (bool, error)
	// FindReschedule returns the request first sent with key and what it
	// moved, by old pickup time, without what the customers paid.
	FindReschedule(ctx context.Context, tenantID, key uuid.UUID) (string, []RescheduledOrder, error)
	// LatestMove returns the move that counts for an order, or nil when the
	// shop never moved it. Answer records the customer's answer to a move;
	// it returns false when the move already had one.
	LatestMove(ctx context.Context, tenantID, orderID uuid.UUID) (*OrderMove, error)
	Answer(ctx context.Context, tenantID, moveID uuid.UUID, answer MoveAnswer, at time.Time) (bool, error)
	// Notify records that the customer was told of a pending move, the
	// first time only, and returns when silence counts as accepted:
	// respondBy, or the deadline set by an earlier call. It returns false
	// when the move has an answer already.
	Notify(ctx context.Context, tenantID, moveID uuid.UUID, at, respondBy time.Time) (time.Time, bool, error)
	// AcceptUnanswered marks up to limit moves whose deadline is at or
	// before now accepted, unless their order is no longer in statuses, and
	// returns those orders.
	AcceptUnanswered(ctx context.Context, tenantID uuid.UUID, now time.Time, statuses []Status, limit int32) ([]uuid.UUID, error)
	// MoveOrder stores an order's new schedule and its place in move r,
	// waiting for the customer's answer; an answer still awaited for an
	// earlier move is superseded.
	MoveOrder(ctx context.Context, tenantID uuid.UUID, r RescheduleRecord, m RescheduledOrder, s Schedule) error
	// Audit and Publish write a staff action's audit entry and outbox
	// events, in the transaction making the change.
	Audit(ctx context.Context, e audit.Entry) error
	Publish(ctx context.Context, e outbox.Event) error
}

// Cart limits.
const (
	maxCartLines   = 30
	maxLineItems   = 1000
	suggestHorizon = scheduling.SuggestDays + 1
)

// ItemRequest is one line of a cart.
type ItemRequest struct {
	VariantID uuid.UUID
	Quantity  int32
}

// QuoteRequest is a cart and the pickup time the customer wants.
type QuoteRequest struct {
	Items    []ItemRequest
	PickupAt time.Time
}

// QuotedItem is a cart line priced by the server.
type QuotedItem struct {
	VariantID         uuid.UUID
	ProductName       string
	VariantName       string
	Quantity          int32
	UnitPriceIDR      int64
	LineTotalIDR      int64
	ProductionMinutes int32
	MinNoticeHours    int32
}

// Quote is what an order would be, all computed on the server: prices,
// the down payment, and the schedule (§14, §15). It saves nothing.
type Quote struct {
	Items       []QuotedItem
	SubtotalIDR int64
	TaxIDR      int64 // 0 until the tax policy is set (§27)
	TotalIDR    int64
	// Schedule is set when the pickup time works. Otherwise Rejection says
	// why, and Suggestion, when set, is the nearest pickup that works.
	Schedule   *scheduling.Plan
	Rejection  *scheduling.Rejection
	Suggestion *scheduling.Plan
	// DPRequiredIDR is the first payment of an order paid with a DP; it is
	// the total when full payment is required. Set with Schedule.
	DPRequiredIDR int64
	// FullPaymentRequired means the first payment is the total, for
	// FullPaymentReason. Set with Schedule.
	FullPaymentRequired bool
	FullPaymentReason   FullPaymentReason
	// PaymentOptions are the methods the customer may pay with, each with
	// its "Biaya admin". Set with Schedule.
	PaymentOptions []PaymentOption
	// TermsVersion is the version of the terms the customer accepts by
	// placing the order.
	TermsVersion string
}

// FullPaymentReason says why an order must be paid in full at once.
type FullPaymentReason string

// Why full payment is required (§14).
const (
	// FullPaymentSmallOrder: the total is below the DP threshold, and a DP
	// would mean two payments and two fees for a small order.
	FullPaymentSmallOrder FullPaymentReason = "small_order"
	// FullPaymentSchedule: the balance would fall due before the DP.
	FullPaymentSchedule FullPaymentReason = "schedule"
)

// PaymentOption is a method the customer may pay with and its "Biaya
// admin" on the DP and on the whole total.
type PaymentOption struct {
	Method     payments.Method
	DPFeeIDR   *int64 // nil when the order may not be paid with a DP
	FullFeeIDR int64
}

// Deps are what Checkout works with.
type Deps struct {
	Catalog   Catalog
	Schedules Schedules
	Policies  Policies
	Repo      Repository
	Customers Customers
	Ledger    Ledger
	Provider  payments.Provider
	Tx        Transactor
	Tenants   identity.TenantResolver
	Clock     clock.Clock
	Logger    *slog.Logger
}

// Checkout prices carts, places orders, and shows customers their orders.
// Quotes are for anyone, signed in or not, so the tenant comes from the
// request; placing an order needs a customer signed in with WhatsApp.
type Checkout struct {
	catalog   Catalog
	schedules Schedules
	policies  Policies
	repo      Repository
	customers Customers
	ledger    Ledger
	provider  payments.Provider
	tx        Transactor
	tenants   identity.TenantResolver
	clock     clock.Clock
	logger    *slog.Logger
}

// NewCheckout returns a Checkout over d.
func NewCheckout(d Deps) *Checkout {
	return &Checkout{
		catalog: d.Catalog, schedules: d.Schedules, policies: d.Policies, repo: d.Repo, customers: d.Customers,
		ledger: d.Ledger, provider: d.Provider, tx: d.Tx, tenants: d.Tenants, clock: d.Clock, logger: d.Logger,
	}
}

// committed are the statuses whose orders fix a batch's shopping cutoff.
func committed() []Status {
	return slices.DeleteFunc(slices.Clone(Statuses), func(s Status) bool { return !s.CountsForProduction() })
}

// Quote prices a cart and checks its pickup time. A pickup time that does
// not work is part of the quote, not an error; a cart that cannot be
// ordered is a *apperr.ValidationError on "items" or "pickup_at".
func (c *Checkout) Quote(ctx context.Context, req QuoteRequest) (Quote, error) {
	if err := validateCart(req); err != nil {
		return Quote{}, err
	}
	tenant := c.tenants.TenantID(ctx)
	q, err := c.price(ctx, tenant, req.Items)
	if err != nil {
		return Quote{}, err
	}
	q.TermsVersion = TermsVersion

	policy, err := c.policies.Policy(ctx, tenant)
	if err != nil {
		return Quote{}, err
	}
	if policy.MinOrderIDR > 0 && q.TotalIDR < policy.MinOrderIDR {
		return Quote{}, &apperr.ValidationError{Fields: map[string]string{"items": "Minimal pesanan " + formatIDR(policy.MinOrderIDR) + "."}}
	}
	ingredients, err := c.ingredientCost(ctx, tenant, req.Items)
	if err != nil {
		return Quote{}, err
	}
	dp, err := payments.DPRequired(policy, q.TotalIDR, ingredients)
	if err != nil {
		return Quote{}, err
	}

	settings, err := c.schedules.Settings(ctx, tenant)
	if err != nil {
		return Quote{}, err
	}
	from := clock.DateOf(req.PickupAt).AddDays(-1)
	to := from.AddDays(suggestHorizon + 1)
	closed, err := c.schedules.ClosedDates(ctx, tenant, from, to)
	if err != nil {
		return Quote{}, err
	}
	cutoffs, err := c.repo.BatchCutoffs(ctx, tenant, from, to, committed())
	if err != nil {
		return Quote{}, err
	}
	sr := scheduling.Request{
		Now: c.clock.Now(), PickupAt: req.PickupAt, Closed: closed, BatchCutoffs: cutoffs,
		BalanceDueHoursBefore: policy.BalanceDueHoursBefore, DPValidFor: policy.DPInvoiceValidFor(),
	}
	for _, it := range q.Items {
		sr.Items = append(sr.Items, scheduling.Item{ProductionMinutes: it.ProductionMinutes, MinNoticeHours: it.MinNoticeHours})
	}

	plan, err := settings.Plan(sr)
	var rejection *scheduling.Rejection
	switch {
	case errors.As(err, &rejection):
		q.Rejection = rejection
		if suggestion, ok := settings.Suggest(sr); ok {
			q.Suggestion = &suggestion
		}
	case err != nil:
		return Quote{}, err
	default:
		q.Schedule = &plan
		q.DPRequiredIDR = dp
		switch {
		case !policy.DPAllowed(q.TotalIDR):
			q.FullPaymentRequired, q.FullPaymentReason = true, FullPaymentSmallOrder
		case plan.FullPaymentRequired:
			q.FullPaymentRequired, q.FullPaymentReason = true, FullPaymentSchedule
		}
		if q.FullPaymentRequired {
			q.DPRequiredIDR = q.TotalIDR
		}
		if q.PaymentOptions, err = c.paymentOptions(ctx, tenant, q); err != nil {
			return Quote{}, err
		}
	}
	return q, nil
}

// paymentOptions prices every enabled method on the DP, when the order may
// be paid with one, and on the whole total.
func (c *Checkout) paymentOptions(ctx context.Context, tenant uuid.UUID, q Quote) ([]PaymentOption, error) {
	rules, err := c.policies.FeeRules(ctx, tenant)
	if err != nil {
		return nil, err
	}
	var out []PaymentOption
	for _, m := range payments.Methods {
		rule, ok := rules[m]
		if !ok || !rule.Enabled {
			continue
		}
		o := PaymentOption{Method: m}
		if o.FullFeeIDR, err = rule.Fee(q.TotalIDR); err != nil {
			return nil, err
		}
		if !q.FullPaymentRequired {
			fee, err := rule.Fee(q.DPRequiredIDR)
			if err != nil {
				return nil, err
			}
			o.DPFeeIDR = &fee
		}
		out = append(out, o)
	}
	return out, nil
}

// formatIDR writes rupiah the Indonesian way: Rp150.000.
func formatIDR(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "." + s[i:]
	}
	return "Rp" + s
}

func validateCart(req QuoteRequest) error {
	f := apperr.Fields{}
	f.Check(len(req.Items) > 0, "items", "Keranjang masih kosong.")
	f.Check(len(req.Items) <= maxCartLines, "items", "Paling banyak 30 jenis kue dalam satu pesanan.")
	seen := map[uuid.UUID]bool{}
	for _, it := range req.Items {
		f.Check(it.VariantID != uuid.Nil, "items", "Pilih kuenya.")
		f.Check(!seen[it.VariantID], "items", "Kue yang sama muncul dua kali di keranjang; gabungkan jumlahnya.")
		f.Check(it.Quantity >= 1 && it.Quantity <= maxLineItems, "items", "Jumlah setiap kue 1 sampai 1000.")
		seen[it.VariantID] = true
	}
	f.Check(!req.PickupAt.IsZero(), "pickup_at", "Pilih tanggal dan jam pengambilan.")
	return f.Err()
}

// price reads every variant from the catalog and prices the cart with the
// server's prices; nothing the client sends about money is used.
func (c *Checkout) price(ctx context.Context, tenant uuid.UUID, items []ItemRequest) (Quote, error) {
	ids := make([]uuid.UUID, len(items))
	for i, it := range items {
		ids[i] = it.VariantID
	}
	variants, err := c.catalog.Variants(ctx, tenant, ids)
	if err != nil {
		return Quote{}, err
	}
	byID := make(map[uuid.UUID]catalog.VariantSummary, len(variants))
	for _, v := range variants {
		byID[v.ID] = v
	}

	var q Quote
	for _, it := range items {
		v, ok := byID[it.VariantID]
		if !ok || !v.OnSale() {
			return Quote{}, &apperr.ValidationError{Fields: map[string]string{"items": "Ada kue yang sudah tidak dijual. Muat ulang keranjang."}}
		}
		line := int64(it.Quantity) * v.PriceIDR
		q.Items = append(q.Items, QuotedItem{
			VariantID: v.ID, ProductName: v.ProductName, VariantName: v.Name, Quantity: it.Quantity,
			UnitPriceIDR: v.PriceIDR, LineTotalIDR: line, ProductionMinutes: v.ProductionMinutes, MinNoticeHours: v.MinNoticeHours,
		})
		q.SubtotalIDR += line
	}
	q.TotalIDR = q.SubtotalIDR + q.TaxIDR
	f := apperr.Fields{}
	f.Check(q.TotalIDR > 0, "items", "Total pesanan tidak boleh Rp0.")
	f.Check(q.TotalIDR <= payments.MaxOrderTotalIDR, "items", "Total pesanan terlalu besar.")
	return q, f.Err()
}

// ingredientCost estimates the cart's ingredients for the DP. Ingredients
// without a pack price are left out, and logged so the owner can fill them in.
func (c *Checkout) ingredientCost(ctx context.Context, tenant uuid.UUID, items []ItemRequest) (int64, error) {
	ids := make([]uuid.UUID, len(items))
	for i, it := range items {
		ids[i] = it.VariantID
	}
	costs, err := c.catalog.IngredientCosts(ctx, tenant, ids)
	if err != nil {
		return 0, err
	}
	var total int64
	var unpriced []uuid.UUID
	for _, it := range items {
		cost := costs[it.VariantID]
		total += int64(it.Quantity) * cost.PerItemIDR
		for _, ing := range cost.Unpriced {
			if !slices.Contains(unpriced, ing) {
				unpriced = append(unpriced, ing)
			}
		}
	}
	if len(unpriced) > 0 {
		c.logger.WarnContext(ctx, "DP estimate leaves out ingredients without a pack price", slog.Any("ingredient_ids", unpriced))
	}
	return total, nil
}
