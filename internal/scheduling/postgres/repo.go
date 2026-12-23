// Package postgres implements scheduling.Repository on the sqlc queries.
package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db"
	"github.com/Zefanrakh/kue-preorder/internal/scheduling"
)

// Repository implements scheduling.Repository.
type Repository struct {
	db *db.DB
}

var _ scheduling.Repository = (*Repository)(nil)

// NewRepository returns a repository over d.
func NewRepository(d *db.DB) *Repository {
	return &Repository{db: d}
}

// q runs queries in the transaction ctx carries, or else on the pool: inside
// db.Tx a query must never take a second connection (docs/architecture.md §5).
func (r *Repository) q(ctx context.Context) *Queries {
	return New(r.db.Conn(ctx))
}

// Settings implements scheduling.Repository.
func (r *Repository) Settings(ctx context.Context, tenantID uuid.UUID) (scheduling.Settings, error) {
	row, err := r.q(ctx).GetScheduleSettings(ctx, tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return scheduling.Settings{}, scheduling.ErrNotFound
	}
	if err != nil {
		return scheduling.Settings{}, err
	}
	return toSettings(row), nil
}

// SaveSettings implements scheduling.Repository.
func (r *Repository) SaveSettings(ctx context.Context, tenantID uuid.UUID, s scheduling.Settings, at time.Time) (scheduling.Settings, error) {
	row, err := r.q(ctx).UpsertScheduleSettings(ctx, UpsertScheduleSettingsParams{
		TenantID: tenantID, ShoppingBufferHours: s.ShoppingBufferHours, DailyCapacityMinutes: s.DailyCapacityMinutes,
		PickupWindowStart: fromTimeOfDay(s.PickupStart), PickupWindowEnd: fromTimeOfDay(s.PickupEnd),
		RescheduleAnswerHours: s.RescheduleAnswerHours, Now: at,
	})
	if err != nil {
		return scheduling.Settings{}, err
	}
	return toSettings(row), nil
}

// ClosedDates implements scheduling.Repository.
func (r *Repository) ClosedDates(ctx context.Context, tenantID uuid.UUID, from, to clock.Date) ([]scheduling.ClosedDate, error) {
	rows, err := r.q(ctx).ListClosedDates(ctx, ListClosedDatesParams{TenantID: tenantID, FromDate: db.Date(from), ToDate: db.Date(to)})
	if err != nil {
		return nil, err
	}
	out := make([]scheduling.ClosedDate, len(rows))
	for i, row := range rows {
		out[i] = toClosedDate(row)
	}
	return out, nil
}

// AddClosedDate implements scheduling.Repository.
func (r *Repository) AddClosedDate(ctx context.Context, tenantID uuid.UUID, d clock.Date, reason string, at time.Time) (scheduling.ClosedDate, error) {
	row, err := r.q(ctx).AddClosedDate(ctx, AddClosedDateParams{TenantID: tenantID, Date: db.Date(d), Reason: reason, Now: at})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique_violation on (tenant_id, date)
		return scheduling.ClosedDate{}, &scheduling.ValidationError{Fields: map[string]string{"date": "Tanggal ini sudah diliburkan."}, Conflict: true}
	}
	if err != nil {
		return scheduling.ClosedDate{}, err
	}
	return toClosedDate(row), nil
}

// RemoveClosedDate implements scheduling.Repository.
func (r *Repository) RemoveClosedDate(ctx context.Context, tenantID uuid.UUID, d clock.Date) error {
	n, err := r.q(ctx).RemoveClosedDate(ctx, RemoveClosedDateParams{TenantID: tenantID, Date: db.Date(d)})
	if err != nil {
		return err
	}
	if n == 0 {
		return scheduling.ErrNotFound
	}
	return nil
}

func toSettings(row ScheduleSetting) scheduling.Settings {
	return scheduling.Settings{
		ShoppingBufferHours: row.ShoppingBufferHours, DailyCapacityMinutes: row.DailyCapacityMinutes,
		PickupStart: toTimeOfDay(row.PickupWindowStart), PickupEnd: toTimeOfDay(row.PickupWindowEnd),
		RescheduleAnswerHours: row.RescheduleAnswerHours, UpdatedAt: row.UpdatedAt,
	}
}

func toClosedDate(row ClosedDate) scheduling.ClosedDate {
	return scheduling.ClosedDate{Date: db.FromDate(row.Date), Reason: row.Reason, CreatedAt: row.CreatedAt}
}

const microsPerMinute = int64(time.Minute / time.Microsecond)

func toTimeOfDay(t pgtype.Time) scheduling.TimeOfDay {
	return scheduling.TimeOfDay(t.Microseconds / microsPerMinute)
}

func fromTimeOfDay(t scheduling.TimeOfDay) pgtype.Time {
	return pgtype.Time{Microseconds: int64(t) * microsPerMinute, Valid: true}
}
