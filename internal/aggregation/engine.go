package aggregation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/catalog"
	"github.com/Zefanrakh/kue-preorder/internal/inventory"
	"github.com/Zefanrakh/kue-preorder/internal/orders"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/audit"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
	"github.com/Zefanrakh/kue-preorder/internal/platform/outbox"
)

// Orders is what aggregation reads from orders; orders.Reader implements it.
type Orders interface {
	CommittedItems(ctx context.Context, tenantID uuid.UUID, date clock.Date) ([]orders.CommittedItem, error)
	BatchCutoffs(ctx context.Context, tenantID uuid.UUID, from, to clock.Date) (map[clock.Date]time.Time, error)
}

// Catalog is what aggregation reads from the catalog; catalog.Reader
// implements it.
type Catalog interface {
	ComponentUses(ctx context.Context, tenantID uuid.UUID, variantIDs []uuid.UUID) ([]catalog.ComponentUse, error)
	RecipeModels(ctx context.Context, tenantID uuid.UUID, componentIDs []uuid.UUID) ([]catalog.RecipeModel, error)
	DefaultPacks(ctx context.Context, tenantID uuid.UUID, ingredientIDs []uuid.UUID) ([]catalog.DefaultPack, error)
	Labels(ctx context.Context, tenantID uuid.UUID) (catalog.Labels, error)
	Variants(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID) ([]catalog.VariantSummary, error)
}

// Stock tells how much of each ingredient a batch made on date may count on
// (§12): stock the batches share, and what was bought fresh for the batch
// alone; inventory.Reader implements it.
type Stock interface {
	Usable(ctx context.Context, tenantID uuid.UUID, date clock.Date, ingredientIDs []uuid.UUID) (map[uuid.UUID]inventory.Count, error)
}

// Transactor runs a unit of work in one transaction; *db.DB implements it.
type Transactor interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
}

// BatchStatus is where a batch is in production.
type BatchStatus string

// Batch statuses (§9.7). M3.1 only opens batches; M3.3 locks and closes them.
const (
	BatchOpen         BatchStatus = "open"
	BatchLocked       BatchStatus = "locked"
	BatchInProduction BatchStatus = "in_production"
	BatchDone         BatchStatus = "done"
)

// Batch is the production of one date.
type Batch struct {
	ID     uuid.UUID
	Date   clock.Date
	Status BatchStatus
	// ComputedAt is when the last computation succeeded; nil before one has.
	ComputedAt *time.Time
	// Error says why the last computation failed, for the CMS; empty once
	// one succeeds.
	Error     string
	UpdatedAt time.Time
}

// Summary is a batch as the list of batches shows it.
type Summary struct {
	Batch
	LinesToBuy int32
	// CostIDR sums the lines whose pack has a price.
	CostIDR int64
}

// Result is what one computation of a batch writes (§11).
type Result struct {
	// Variants is how many of each variant the batch's orders make.
	Variants   []VariantTotal
	Components []ComponentTotal
	Lines      []Line
}

// Repository is the persistence port of aggregation. It works in the
// caller's transaction.
type Repository interface {
	// EnsureBatch creates the batch of date unless it exists. Like LockBatch
	// it first waits for any other transaction holding a batch of the tenant:
	// batches share one stock, so their computations take turns.
	EnsureBatch(ctx context.Context, tenantID uuid.UUID, date clock.Date, at time.Time) error
	// LockBatch returns the batch of date and holds its row until the
	// transaction ends. GetBatch reads it with a share lock: in a
	// transaction, no computation of the batch commits until it ends, so
	// what is read with it comes from one computation. Both return
	// apperr.ErrNotFound.
	LockBatch(ctx context.Context, tenantID uuid.UUID, date clock.Date) (Batch, error)
	GetBatch(ctx context.Context, tenantID uuid.UUID, date clock.Date) (Batch, error)
	ListBatches(ctx context.Context, tenantID uuid.UUID, from, to clock.Date) ([]Summary, error)
	// UpcomingDates returns the dates from on whose batch is not done.
	UpcomingDates(ctx context.Context, tenantID uuid.UUID, from clock.Date) ([]clock.Date, error)
	// ClaimedBefore returns, per ingredient, the stock the batches before
	// date that are not done count on.
	ClaimedBefore(ctx context.Context, tenantID uuid.UUID, date clock.Date, ingredientIDs []uuid.UUID) (map[uuid.UUID]int64, error)
	Variants(ctx context.Context, tenantID, batchID uuid.UUID) ([]VariantTotal, error)
	Components(ctx context.Context, tenantID, batchID uuid.UUID) ([]ComponentTotal, error)
	Lines(ctx context.Context, tenantID, batchID uuid.UUID) ([]Line, error)
	// SaveResult replaces the batch's variant and component totals, writes
	// its lines without touching what procurement set, drops the lines no
	// longer needed that nobody ordered, and marks the batch computed.
	SaveResult(ctx context.Context, tenantID, batchID uuid.UUID, r Result, at time.Time) error
	// MarkFailed records why the batch of date could not be computed,
	// creating it when needed.
	MarkFailed(ctx context.Context, tenantID uuid.UUID, date clock.Date, reason string, at time.Time) error
	// SetStatus moves the batch of date to s, only from one of from; it
	// reports whether it did.
	SetStatus(ctx context.Context, tenantID uuid.UUID, date clock.Date, from []BatchStatus, s BatchStatus, at time.Time) (bool, error)
	// OpenDates returns the dates whose batch is open, oldest first.
	OpenDates(ctx context.Context, tenantID uuid.UUID) ([]clock.Date, error)
	// AddProcured adds to a line what procurement ordered and received
	// (deltas, M4) and sets its status from them; apperr.ErrNotFound when the
	// batch has no such line.
	AddProcured(ctx context.Context, tenantID, batchID, ingredientID uuid.UUID, ordered, received int64, at time.Time) error
	// Audit and Publish write a staff action's audit entry and outbox
	// events, in the transaction making the change.
	Audit(ctx context.Context, e audit.Entry) error
	Publish(ctx context.Context, e outbox.Event) error
}

// EngineDeps are what Engine works with.
type EngineDeps struct {
	Repo    Repository
	Orders  Orders
	Catalog Catalog
	Stock   Stock
	Tx      Transactor
	Clock   clock.Clock
	Logger  *slog.Logger
}

// Engine computes batches (§11). A computation of a date runs in one
// transaction with the batch's row locked, reads everything again, and
// writes the whole result, so it is idempotent: running it twice, or twice
// at once, leaves the same shopping list.
type Engine struct {
	repo    Repository
	orders  Orders
	catalog Catalog
	stock   Stock
	tx      Transactor
	clock   clock.Clock
	logger  *slog.Logger
}

// NewEngine returns an Engine over d.
func NewEngine(d EngineDeps) *Engine {
	return &Engine{repo: d.Repo, orders: d.Orders, catalog: d.Catalog, stock: d.Stock, tx: d.Tx, clock: d.Clock, logger: d.Logger}
}

// Recompute computes the batch of date again. When a recipe cannot be
// evaluated, the batch keeps its last shopping list, is marked failed with a
// reason naming the component and the ingredient, and the returned error
// wraps a *RecipeError; nothing is guessed (§11). A done batch is left as it
// is: it records what its day made, and its stock was already taken out, so
// an order cancelled or refunded after "Produksi selesai" changes nothing.
func (e *Engine) Recompute(ctx context.Context, tenant uuid.UUID, date clock.Date) error {
	now := e.clock.Now()
	err := e.tx.Tx(ctx, func(ctx context.Context) error {
		if err := e.repo.EnsureBatch(ctx, tenant, date, now); err != nil {
			return err
		}
		b, err := e.repo.LockBatch(ctx, tenant, date)
		if err != nil {
			return err
		}
		if b.Status == BatchDone {
			return nil
		}
		variants, components, needs, err := e.totals(ctx, tenant, date)
		if err != nil {
			return err
		}
		existing, err := e.repo.Lines(ctx, tenant, b.ID)
		if err != nil {
			return err
		}
		ids := ingredientIDs(needs, existing)
		stock, err := e.available(ctx, tenant, date, ids)
		if err != nil {
			return err
		}
		packs, err := e.catalog.DefaultPacks(ctx, tenant, ids)
		if err != nil {
			return err
		}
		byIngredient := make(map[uuid.UUID]catalog.DefaultPack, len(packs))
		for _, p := range packs {
			byIngredient[p.IngredientID] = p
		}
		return e.repo.SaveResult(ctx, tenant, b.ID, Result{
			Variants: variants, Components: components, Lines: Shop(needs, stock, existing, byIngredient),
		}, now)
	})
	if err == nil {
		return nil
	}
	var re *RecipeError
	if errors.As(err, &re) {
		reason := e.describe(ctx, tenant, re)
		if mErr := e.repo.MarkFailed(ctx, tenant, date, reason, now); mErr != nil {
			err = errors.Join(err, fmt.Errorf("mark batch failed: %w", mErr))
		}
	}
	return fmt.Errorf("recompute batch %s: %w", date, err)
}

// available is the stock a batch may count on: what inventory says is
// usable on its date, less what the earlier batches already count on. Stock
// is allocated by date, so no gram counts twice; when an earlier batch's
// claim grows, RecomputeFrom takes it back from the later ones. Earlier
// claims are subtracted whole even where they rest on lots that would not
// last until date, which can only make a batch buy more, never less (§12).
// What was bought fresh for this batch alone (Own, never) is not shared:
// no other batch counts on it, so no earlier claim is taken from it, and an
// earlier claim of such an ingredient rests on that batch's own lots.
func (e *Engine) available(ctx context.Context, tenant uuid.UUID, date clock.Date, ids []uuid.UUID) (map[uuid.UUID]int64, error) {
	if len(ids) == 0 {
		return map[uuid.UUID]int64{}, nil
	}
	usable, err := e.stock.Usable(ctx, tenant, date, ids)
	if err != nil {
		return nil, err
	}
	claimed, err := e.repo.ClaimedBefore(ctx, tenant, date, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]int64, len(usable))
	for id, c := range usable {
		out[id] = max(c.Shared-claimed[id], 0) + c.Own
	}
	return out, nil
}

// totals reads the batch's items and recipes: how many of each variant the
// items make, then levels 1 and 2. A variant without components still
// counts as made.
func (e *Engine) totals(ctx context.Context, tenant uuid.UUID, date clock.Date) ([]VariantTotal, []ComponentTotal, []Need, error) {
	items, err := e.orders.CommittedItems(ctx, tenant, date)
	if err != nil {
		return nil, nil, nil, err
	}
	variants := VariantTotals(items)
	if len(variants) == 0 {
		return nil, nil, nil, nil
	}
	ids := make([]uuid.UUID, len(variants))
	for i, v := range variants {
		ids[i] = v.VariantID
	}
	uses, err := e.catalog.ComponentUses(ctx, tenant, ids)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(uses) == 0 {
		return variants, nil, nil, nil
	}
	var components []uuid.UUID
	for _, u := range uses {
		components = append(components, u.ComponentID)
	}
	models, err := e.catalog.RecipeModels(ctx, tenant, components)
	var broken *catalog.BrokenRecipeError
	if errors.As(err, &broken) {
		return nil, nil, nil, &RecipeError{ComponentID: broken.ComponentID, IngredientID: broken.IngredientID, Err: err}
	}
	if err != nil {
		return nil, nil, nil, err
	}
	totals, needs, err := Totals(items, uses, models)
	if err != nil {
		return nil, nil, nil, err
	}
	return variants, totals, needs, nil
}

// describe says in the CMS's words which recipe failed.
func (e *Engine) describe(ctx context.Context, tenant uuid.UUID, re *RecipeError) string {
	component, ingredient := re.ComponentID.String(), re.IngredientID.String()
	if labels, err := e.catalog.Labels(ctx, tenant); err == nil {
		if c, ok := labels.Components[re.ComponentID]; ok {
			component = c.Name
		}
		if i, ok := labels.Ingredients[re.IngredientID]; ok {
			ingredient = i.Name
		}
	}
	return fmt.Sprintf("Resep %s untuk bahan %s tidak bisa dihitung. Periksa resepnya di katalog.", component, ingredient)
}

// RecomputeFrom computes the batch of date again, then every later batch
// that is not done, in date order: stock is allocated by date, so a change
// to one batch can change what the later ones may count on. The dates in
// also, on or after date, are computed in their turn even when they have no
// batch yet: an order that moves there must not count on stock its old batch
// still claims. It returns how many it computed and every failure; one
// failing batch does not stop the others.
func (e *Engine) RecomputeFrom(ctx context.Context, tenant uuid.UUID, date clock.Date, also ...clock.Date) (int, error) {
	return e.recomputeOnward(ctx, tenant, date, append([]clock.Date{date}, also...))
}

// RecomputeUpcoming computes again every batch from today on that is not
// done, in date order, after a recipe or the stock changed. It returns how
// many it computed and every failure; one failing batch does not stop the
// others.
func (e *Engine) RecomputeUpcoming(ctx context.Context, tenant uuid.UUID) (int, error) {
	return e.recomputeOnward(ctx, tenant, clock.DateOf(e.clock.Now()), nil)
}

// recomputeOnward computes the batches from from on, and the dates in due, in
// date order. It asks for the next batch after each one instead of listing
// them once: while it runs, another computation may add a batch later on that
// counted stock this one has just claimed for an earlier day. Computations
// take turns (EnsureBatch), so such a batch is either seen here, and computed
// again, or computed after this claim is in.
func (e *Engine) recomputeOnward(ctx context.Context, tenant uuid.UUID, from clock.Date, due []clock.Date) (int, error) {
	n := 0
	var errs []error
	for {
		dates, err := e.repo.UpcomingDates(ctx, tenant, from)
		if err != nil {
			return n, errors.Join(append(errs, err)...)
		}
		for _, d := range due {
			if !d.Before(from) {
				dates = append(dates, d)
			}
		}
		if len(dates) == 0 {
			return n, errors.Join(errs...)
		}
		next := slices.MinFunc(dates, clock.Date.Compare)
		if err := e.Recompute(ctx, tenant, next); err != nil {
			errs = append(errs, err)
		} else {
			n++
		}
		from = next.AddDays(1)
	}
}

// ErrBrokenRecipe refuses a manual recomputation that hit a broken recipe;
// the batch shows the reason.
var ErrBrokenRecipe = &apperr.PreconditionError{
	Reason:  "broken_recipe",
	Message: "Ada resep yang tidak bisa dihitung. Periksa resepnya di katalog, lalu hitung ulang.",
}

func ingredientIDs(needs []Need, lines []Line) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	var ids []uuid.UUID
	add := func(id uuid.UUID) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, n := range needs {
		add(n.IngredientID)
	}
	for _, l := range lines {
		add(l.IngredientID)
	}
	return ids
}
