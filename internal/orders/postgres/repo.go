// Package postgres implements orders.Repository on the sqlc queries. Every
// query runs through db.Conn, so it joins the caller's transaction when
// there is one (platform/db.Tx).
package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Zefanrakh/kue-preorder/internal/orders"
	"github.com/Zefanrakh/kue-preorder/internal/payments"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/audit"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db"
	"github.com/Zefanrakh/kue-preorder/internal/platform/outbox"
)

// Repository implements orders.Repository.
type Repository struct {
	db *db.DB
}

var _ orders.Repository = (*Repository)(nil)

// NewRepository returns a repository over d.
func NewRepository(d *db.DB) *Repository {
	return &Repository{db: d}
}

func (r *Repository) q(ctx context.Context) *Queries {
	return New(r.db.Conn(ctx))
}

// statusNames never returns nil: a nil slice would reach the query as NULL.
func statusNames(statuses []orders.Status) []string {
	names := make([]string, len(statuses))
	for i, s := range statuses {
		names[i] = string(s)
	}
	return names
}

// BatchCutoffs implements orders.Repository.
func (r *Repository) BatchCutoffs(ctx context.Context, tenantID uuid.UUID, from, to clock.Date, statuses []orders.Status, except ...uuid.UUID) (map[clock.Date]time.Time, error) {
	if except == nil {
		except = []uuid.UUID{} // a nil slice would reach the query as NULL
	}
	rows, err := r.q(ctx).BatchCutoffs(ctx, BatchCutoffsParams{
		TenantID: tenantID, FromDate: db.Date(from), ToDate: db.Date(to), Statuses: statusNames(statuses), ExceptIds: except,
	})
	if err != nil {
		return nil, err
	}
	out := make(map[clock.Date]time.Time, len(rows))
	for _, row := range rows {
		out[db.FromDate(row.ProductionDate)] = row.Cutoff
	}
	return out, nil
}

// LockCustomer implements orders.Repository.
func (r *Repository) LockCustomer(ctx context.Context, customerID uuid.UUID) error {
	return r.q(ctx).LockCustomerOrders(ctx, customerID.String())
}

// FindByIdempotencyKey implements orders.Repository.
func (r *Repository) FindByIdempotencyKey(ctx context.Context, tenantID, customerID, key uuid.UUID) (uuid.UUID, error) {
	id, err := r.q(ctx).FindOrderByIdempotencyKey(ctx, FindOrderByIdempotencyKeyParams{TenantID: tenantID, CustomerID: customerID, IdempotencyKey: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, apperr.ErrNotFound
	}
	return id, err
}

// CountByStatus implements orders.Repository.
func (r *Repository) CountByStatus(ctx context.Context, tenantID, customerID uuid.UUID, status orders.Status) (int, error) {
	n, err := r.q(ctx).CountCustomerOrders(ctx, CountCustomerOrdersParams{TenantID: tenantID, CustomerID: customerID, Status: string(status)})
	return int(n), err
}

// Insert implements orders.Repository.
func (r *Repository) Insert(ctx context.Context, tenantID uuid.UUID, o orders.Order, idempotencyKey uuid.UUID, at time.Time) (bool, error) {
	var email *string
	if o.CustomerEmail != "" {
		email = &o.CustomerEmail
	}
	q := r.q(ctx)
	_, err := q.InsertOrder(ctx, InsertOrderParams{
		ID: o.ID, TenantID: tenantID, CustomerID: o.CustomerID, ChannelKey: "web", Code: o.Code,
		Status: string(o.Status), PaymentStatus: string(o.Payment), FulfillmentType: string(o.Fulfillment),
		PickupAt: o.PickupAt, ProductionStartAt: o.ProductionStart, ProductionDate: db.Date(o.ProductionDate),
		ShoppingCutoffAt: o.ShoppingCutoffAt, DpDueAt: o.DPDueAt, BalanceDueAt: o.BalanceDueAt,
		SubtotalIdr: o.SubtotalIDR, TaxIdr: o.TaxIDR, ShippingIdr: o.ShippingIDR, TotalIdr: o.TotalIDR,
		DpRequiredIdr: o.DPRequiredIDR, FullPaymentRequired: o.FullPaymentRequired, TermsVersion: o.TermsVersion,
		IdempotencyKey: idempotencyKey, Notes: o.Notes, CustomerName: o.CustomerName, CustomerPhone: o.CustomerPhone,
		CustomerEmail: email, Now: at,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // the code is taken
	}
	if err != nil {
		return false, err
	}
	for _, it := range o.Items {
		if err := q.InsertOrderItem(ctx, InsertOrderItemParams{
			TenantID: tenantID, OrderID: o.ID, VariantID: it.VariantID, ProductName: it.ProductName, VariantName: it.VariantName,
			Quantity: it.Quantity, UnitPriceIdr: it.UnitPriceIDR, ProductionMinutes: it.ProductionMinutes, MinNoticeHours: it.MinNoticeHours,
		}); err != nil {
			return false, fmt.Errorf("insert item %s of order %s: %w", it.VariantID, o.Code, err)
		}
	}
	return true, outbox.Append(ctx, r.db.Conn(ctx), outbox.Event{
		TenantID: tenantID, Aggregate: "order", Type: "order.placed", At: at,
		Payload: map[string]any{"order_id": o.ID, "code": o.Code, "production_date": o.ProductionDate.String()},
	})
}

// Get implements orders.Repository.
func (r *Repository) Get(ctx context.Context, tenantID, id uuid.UUID) (orders.Order, error) {
	row, err := r.q(ctx).GetOrder(ctx, GetOrderParams{TenantID: tenantID, ID: id})
	return r.withItems(ctx, tenantID, row, err)
}

// FindCustomerOrder implements orders.Repository.
func (r *Repository) FindCustomerOrder(ctx context.Context, tenantID, customerID uuid.UUID, code string) (orders.Order, error) {
	row, err := r.q(ctx).GetCustomerOrderByCode(ctx, GetCustomerOrderByCodeParams{TenantID: tenantID, CustomerID: customerID, Code: code})
	return r.withItems(ctx, tenantID, row, err)
}

func (r *Repository) withItems(ctx context.Context, tenantID uuid.UUID, row Order, err error) (orders.Order, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return orders.Order{}, apperr.ErrNotFound
	}
	if err != nil {
		return orders.Order{}, err
	}
	items, err := r.q(ctx).OrderItems(ctx, OrderItemsParams{TenantID: tenantID, OrderID: row.ID})
	if err != nil {
		return orders.Order{}, err
	}
	o := orders.Order{
		ID: row.ID, CustomerID: row.CustomerID, Code: row.Code, Status: orders.Status(row.Status),
		Payment: payments.Status(row.PaymentStatus), Fulfillment: orders.Fulfillment(row.FulfillmentType),
		SubtotalIDR: row.SubtotalIdr, TaxIDR: row.TaxIdr, ShippingIDR: row.ShippingIdr, TotalIDR: row.TotalIdr,
		DPRequiredIDR: row.DpRequiredIdr, FullPaymentRequired: row.FullPaymentRequired,
		PickupAt: row.PickupAt, ProductionStart: row.ProductionStartAt, ProductionDate: db.FromDate(row.ProductionDate),
		ShoppingCutoffAt: row.ShoppingCutoffAt, DPDueAt: row.DpDueAt, BalanceDueAt: row.BalanceDueAt,
		Notes: row.Notes, CustomerName: row.CustomerName, CustomerPhone: row.CustomerPhone,
		TermsVersion: row.TermsVersion, TermsAcceptedAt: row.TermsAcceptedAt, CreatedAt: row.CreatedAt,
	}
	if row.CustomerEmail != nil {
		o.CustomerEmail = *row.CustomerEmail
	}
	for _, it := range items {
		o.Items = append(o.Items, orders.QuotedItem{
			VariantID: it.VariantID, ProductName: it.ProductName, VariantName: it.VariantName, Quantity: it.Quantity,
			UnitPriceIDR: it.UnitPriceIdr, LineTotalIDR: int64(it.Quantity) * it.UnitPriceIdr,
			ProductionMinutes: it.ProductionMinutes, MinNoticeHours: it.MinNoticeHours,
		})
	}
	return o, nil
}

// ListCustomerOrders implements orders.Repository.
func (r *Repository) ListCustomerOrders(ctx context.Context, tenantID, customerID uuid.UUID, limit int32) ([]orders.Summary, error) {
	rows, err := r.q(ctx).ListCustomerOrders(ctx, ListCustomerOrdersParams{TenantID: tenantID, CustomerID: customerID, MaxRows: limit})
	if err != nil {
		return nil, err
	}
	out := make([]orders.Summary, len(rows))
	for i, row := range rows {
		out[i] = orders.Summary{
			ID: row.ID, Code: row.Code, Status: orders.Status(row.Status), Payment: payments.Status(row.PaymentStatus),
			PickupAt: row.PickupAt, TotalIDR: row.TotalIdr, FirstItem: row.FirstItem, ItemCount: row.ItemCount, CreatedAt: row.CreatedAt,
		}
	}
	return out, nil
}

// ActiveOrderDays implements orders.Repository.
func (r *Repository) ActiveOrderDays(ctx context.Context, tenantID uuid.UUID, from, to clock.Date, statuses []orders.Status) (map[clock.Date]int, error) {
	rows, err := r.q(ctx).ActiveOrderDays(ctx, ActiveOrderDaysParams{TenantID: tenantID, FromDate: db.Date(from), ToDate: db.Date(to), Statuses: statusNames(statuses)})
	if err != nil {
		return nil, err
	}
	out := map[clock.Date]int{}
	for _, row := range rows {
		days := []clock.Date{db.FromDate(row.ProductionDate)}
		if pickup := db.FromDate(row.PickupDate); pickup != days[0] {
			days = append(days, pickup) // an order counts once on each of its days
		}
		for _, d := range days {
			if !d.Before(from) && !d.After(to) {
				out[d]++
			}
		}
	}
	return out, nil
}

// LockByCode implements orders.Repository.
func (r *Repository) LockByCode(ctx context.Context, tenantID uuid.UUID, code string) (orders.Order, error) {
	row, err := r.q(ctx).LockOrderByCode(ctx, LockOrderByCodeParams{TenantID: tenantID, Code: code})
	return r.withItems(ctx, tenantID, row, err)
}

// GetByCode implements orders.Repository.
func (r *Repository) GetByCode(ctx context.Context, tenantID uuid.UUID, code string) (orders.Order, error) {
	row, err := r.q(ctx).GetOrderByCode(ctx, GetOrderByCodeParams{TenantID: tenantID, Code: code})
	return r.withItems(ctx, tenantID, row, err)
}

// SetStatus implements orders.Repository.
func (r *Repository) SetStatus(ctx context.Context, tenantID, id uuid.UUID, s orders.Status, p payments.Status, at time.Time) error {
	return r.q(ctx).UpdateOrderStatus(ctx, UpdateOrderStatusParams{
		Status: string(s), PaymentStatus: string(p), Now: at, TenantID: tenantID, ID: id,
	})
}

// ListStaff implements orders.Repository.
func (r *Repository) ListStaff(ctx context.Context, tenantID uuid.UUID, f orders.StaffFilter, limit int32) ([]orders.StaffSummary, error) {
	rows, err := r.q(ctx).ListStaffOrders(ctx, ListStaffOrdersParams{
		TenantID: tenantID, FromDate: db.Date(f.From), ToDate: db.Date(f.To), Statuses: statusNames(f.Statuses),
		Query: f.Query, MaxRows: limit,
	})
	if err != nil {
		return nil, err
	}
	out := make([]orders.StaffSummary, len(rows))
	for i, row := range rows {
		out[i] = orders.StaffSummary{
			Summary: orders.Summary{
				ID: row.ID, Code: row.Code, Status: orders.Status(row.Status), Payment: payments.Status(row.PaymentStatus),
				PickupAt: row.PickupAt, TotalIDR: row.TotalIdr, FirstItem: row.FirstItem, ItemCount: row.ItemCount, CreatedAt: row.CreatedAt,
			},
			ProductionDate: db.FromDate(row.ProductionDate), CustomerName: row.CustomerName, CustomerPhone: row.CustomerPhone,
		}
	}
	return out, nil
}

// AddReschedule implements orders.Repository.
func (r *Repository) AddReschedule(ctx context.Context, tenantID uuid.UUID, rec orders.RescheduleRecord) (bool, error) {
	p := InsertRescheduleRequestParams{
		ID: rec.ID, TenantID: tenantID, IdempotencyKey: rec.IdempotencyKey, Request: rec.Request,
		ReasonCode: string(rec.Reason), ReasonText: rec.Text, CreatedBy: rec.By, Now: rec.At,
	}
	if rec.Move.NewDate != nil {
		p.NewDate = db.Date(*rec.Move.NewDate)
	} else {
		p.ShiftDays = &rec.Move.ShiftDays
	}
	_, err := r.q(ctx).InsertRescheduleRequest(ctx, p)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // the key was used before
	}
	return err == nil, err
}

// FindReschedule implements orders.Repository.
func (r *Repository) FindReschedule(ctx context.Context, tenantID, key uuid.UUID) (string, []orders.RescheduledOrder, error) {
	q := r.q(ctx)
	req, err := q.GetRescheduleRequest(ctx, GetRescheduleRequestParams{TenantID: tenantID, IdempotencyKey: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, apperr.ErrNotFound
	}
	if err != nil {
		return "", nil, err
	}
	rows, err := q.ListOrderReschedules(ctx, ListOrderReschedulesParams{TenantID: tenantID, RequestID: req.ID})
	if err != nil {
		return "", nil, err
	}
	out := make([]orders.RescheduledOrder, len(rows))
	for i, row := range rows {
		out[i] = orders.RescheduledOrder{
			ID: row.ID, CustomerID: row.CustomerID, Code: row.Code, CustomerName: row.CustomerName, CustomerPhone: row.CustomerPhone,
			Status: orders.Status(row.Status), OldPickupAt: row.OldPickupAt, NewPickupAt: row.NewPickupAt,
			OldProductionDate: db.FromDate(row.OldProductionDate), NewProductionDate: db.FromDate(row.NewProductionDate),
		}
	}
	return req.Request, out, nil
}

// MoveOrder implements orders.Repository.
func (r *Repository) MoveOrder(ctx context.Context, tenantID uuid.UUID, rec orders.RescheduleRecord, m orders.RescheduledOrder, s orders.Schedule) error {
	q := r.q(ctx)
	if err := q.UpdateOrderSchedule(ctx, UpdateOrderScheduleParams{
		PickupAt: s.PickupAt, ProductionStartAt: s.ProductionStart, ProductionDate: db.Date(s.ProductionDate),
		ShoppingCutoffAt: s.ShoppingCutoffAt, BalanceDueAt: s.BalanceDueAt, Now: rec.At, TenantID: tenantID, ID: m.ID,
	}); err != nil {
		return err
	}
	if err := q.SupersedeOrderReschedules(ctx, SupersedeOrderReschedulesParams{Now: rec.At, TenantID: tenantID, OrderID: m.ID}); err != nil {
		return err
	}
	return q.InsertOrderReschedule(ctx, InsertOrderRescheduleParams{
		TenantID: tenantID, RequestID: rec.ID, OrderID: m.ID, OldPickupAt: m.OldPickupAt, NewPickupAt: m.NewPickupAt,
		OldProductionDate: db.Date(m.OldProductionDate), NewProductionDate: db.Date(m.NewProductionDate),
	})
}

// LatestMove implements orders.Repository.
func (r *Repository) LatestMove(ctx context.Context, tenantID, orderID uuid.UUID) (*orders.OrderMove, error) {
	row, err := r.q(ctx).LatestOrderReschedule(ctx, LatestOrderRescheduleParams{TenantID: tenantID, OrderID: orderID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &orders.OrderMove{
		ID: row.ID, OldPickupAt: row.OldPickupAt, NewPickupAt: row.NewPickupAt, Reason: orders.RescheduleReason(row.ReasonCode),
		Text: row.ReasonText, Answer: orders.MoveAnswer(row.CustomerResponse), RespondBy: row.RespondBy, AnsweredAt: row.RespondedAt,
	}, nil
}

// Notify implements orders.Repository.
func (r *Repository) Notify(ctx context.Context, tenantID, moveID uuid.UUID, at, respondBy time.Time) (time.Time, bool, error) {
	by, err := r.q(ctx).NotifyOrderReschedule(ctx, NotifyOrderRescheduleParams{Now: at, RespondBy: respondBy, TenantID: tenantID, ID: moveID})
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	return by, err == nil, err
}

// AcceptUnanswered implements orders.Repository.
func (r *Repository) AcceptUnanswered(ctx context.Context, tenantID uuid.UUID, now time.Time, statuses []orders.Status, limit int32) ([]uuid.UUID, error) {
	return r.q(ctx).AcceptUnanswered(ctx, AcceptUnansweredParams{Now: now, TenantID: tenantID, Statuses: statusNames(statuses), MaxRows: limit})
}

// Answer implements orders.Repository.
func (r *Repository) Answer(ctx context.Context, tenantID, moveID uuid.UUID, answer orders.MoveAnswer, at time.Time) (bool, error) {
	n, err := r.q(ctx).AnswerOrderReschedule(ctx, AnswerOrderRescheduleParams{
		CustomerResponse: string(answer), Now: at, TenantID: tenantID, ID: moveID,
	})
	return n > 0, err
}

// Audit implements orders.Repository.
func (r *Repository) Audit(ctx context.Context, e audit.Entry) error {
	return audit.Record(ctx, r.db.Conn(ctx), e)
}

// Publish implements orders.Repository.
func (r *Repository) Publish(ctx context.Context, e outbox.Event) error {
	return outbox.Append(ctx, r.db.Conn(ctx), e)
}

// LockByID implements orders.Repository.
func (r *Repository) LockByID(ctx context.Context, tenantID, id uuid.UUID) (orders.Order, error) {
	row, err := r.q(ctx).LockOrder(ctx, LockOrderParams{TenantID: tenantID, ID: id})
	return r.withItems(ctx, tenantID, row, err)
}

// PastDPDue implements orders.Repository.
func (r *Repository) PastDPDue(ctx context.Context, tenantID uuid.UUID, s orders.Status, p payments.Status, before time.Time, limit int32) ([]uuid.UUID, error) {
	return r.q(ctx).OrdersPastDPDue(ctx, OrdersPastDPDueParams{
		TenantID: tenantID, Status: string(s), PaymentStatus: string(p), Before: before, MaxRows: limit,
	})
}

// PastBalanceDue implements orders.Repository.
func (r *Repository) PastBalanceDue(ctx context.Context, tenantID uuid.UUID, s orders.Status, p payments.Status, before time.Time, limit int32) ([]uuid.UUID, error) {
	return r.q(ctx).OrdersPastBalanceDue(ctx, OrdersPastBalanceDueParams{
		TenantID: tenantID, Status: string(s), PaymentStatus: string(p), Before: before, MaxRows: limit,
	})
}

// CommittedItems implements orders.Repository.
func (r *Repository) CommittedItems(ctx context.Context, tenantID uuid.UUID, date clock.Date, statuses []orders.Status, pays []payments.Status) ([]orders.CommittedItem, error) {
	names := make([]string, len(pays))
	for i, p := range pays {
		names[i] = string(p)
	}
	rows, err := r.q(ctx).CommittedItems(ctx, CommittedItemsParams{
		TenantID: tenantID, ProductionDate: db.Date(date), Statuses: statusNames(statuses), PaymentStatuses: names,
	})
	if err != nil {
		return nil, err
	}
	out := make([]orders.CommittedItem, len(rows))
	for i, row := range rows {
		out[i] = orders.CommittedItem{VariantID: row.VariantID, Quantity: row.Quantity}
	}
	return out, nil
}
