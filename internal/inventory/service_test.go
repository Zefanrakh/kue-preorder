package inventory_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"pgregory.net/rapid"

	"github.com/Zefanrakh/kue-preorder/internal/catalog"
	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/inventory"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/audit"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
	"github.com/Zefanrakh/kue-preorder/internal/platform/outbox"
)

var tenant = uuid.MustParse("00000000-0000-0000-0000-000000000001")

// memStock keeps lots, the ledger, and checks in memory; balances are
// always the sum of the ledger, as in Postgres.
type memStock struct {
	lots      map[uuid.UUID]inventory.Lot
	order     []uuid.UUID // insertion order, which is received order in these tests
	movements []inventory.Movement
	checks    []inventory.Check
	audits    []audit.Entry
	events    []outbox.Event
	locks     []uuid.UUID
	requests  map[string]inventory.Request // by tenant, kind and key
}

func newMemStock() *memStock {
	return &memStock{lots: map[uuid.UUID]inventory.Lot{}, requests: map[string]inventory.Request{}}
}

func requestKey(tenant uuid.UUID, kind inventory.RequestKind, key uuid.UUID) string {
	return tenant.String() + "/" + string(kind) + "/" + key.String()
}

func (m *memStock) GetRequest(_ context.Context, tenant uuid.UUID, kind inventory.RequestKind, key uuid.UUID) (inventory.Request, error) {
	if held, ok := m.requests[requestKey(tenant, kind, key)]; ok {
		return held, nil
	}
	return inventory.Request{}, apperr.ErrNotFound
}

func (m *memStock) ClaimRequest(_ context.Context, tenant uuid.UUID, r inventory.Request) (inventory.Request, bool, error) {
	k := requestKey(tenant, r.Kind, r.Key)
	if held, ok := m.requests[k]; ok {
		return held, false, nil
	}
	m.requests[k] = r
	return r, true, nil
}

func (m *memStock) LockIngredient(_ context.Context, id uuid.UUID) error {
	m.locks = append(m.locks, id)
	return nil
}

func (m *memStock) InsertLot(_ context.Context, _ uuid.UUID, l inventory.Lot, _ uuid.UUID, at time.Time) error {
	l.CreatedAt, l.Balance, l.LastOKAt = at, 0, nil
	m.lots[l.ID] = l
	m.order = append(m.order, l.ID)
	return nil
}

func (m *memStock) InsertMovement(_ context.Context, _ uuid.UUID, mv inventory.Movement) error {
	if l, ok := m.lots[mv.LotID]; !ok || l.IngredientID != mv.IngredientID {
		return errors.New("movement's ingredient is not its lot's")
	}
	m.movements = append(m.movements, mv)
	return nil
}

func (m *memStock) InsertCheck(_ context.Context, _ uuid.UUID, c inventory.Check) error {
	m.checks = append(m.checks, c)
	return nil
}

func (m *memStock) SetLotStatus(_ context.Context, _, id uuid.UUID, s inventory.LotStatus, _ time.Time) error {
	l := m.lots[id]
	l.Status = s
	m.lots[id] = l
	return nil
}

func (m *memStock) view(l inventory.Lot) inventory.Lot {
	l.Balance = 0
	for _, mv := range m.movements {
		if mv.LotID == l.ID {
			l.Balance += mv.Qty
		}
	}
	for _, c := range m.checks {
		if c.LotID == l.ID && c.OK && (l.LastOKAt == nil || c.At.After(*l.LastOKAt)) {
			t := c.At
			l.LastOKAt = &t
		}
	}
	return l
}

func (m *memStock) Lots(_ context.Context, _ uuid.UUID, ids []uuid.UUID, statuses []inventory.LotStatus) ([]inventory.Lot, error) {
	var out []inventory.Lot
	for _, id := range m.order {
		l := m.lots[id]
		if (len(ids) == 0 || slices.Contains(ids, l.IngredientID)) && slices.Contains(statuses, l.Status) {
			out = append(out, m.view(l))
		}
	}
	return out, nil
}

func (m *memStock) GetLot(_ context.Context, _, id uuid.UUID) (inventory.Lot, error) {
	l, ok := m.lots[id]
	if !ok {
		return inventory.Lot{}, apperr.ErrNotFound
	}
	return m.view(l), nil
}

func (m *memStock) ExpireLots(_ context.Context, _ uuid.UUID, now time.Time) (int64, error) {
	var n int64
	for id, l := range m.lots {
		if l.Status == inventory.LotAvailable && l.ExpiresAt != nil && !l.ExpiresAt.After(now) {
			l.Status = inventory.LotExpired
			m.lots[id] = l
			n++
		}
	}
	return n, nil
}

func (m *memStock) Audit(_ context.Context, e audit.Entry) error {
	m.audits = append(m.audits, e)
	return nil
}

func (m *memStock) Publish(_ context.Context, e outbox.Event) error {
	m.events = append(m.events, e)
	return nil
}

// ledger sums an ingredient's movements.
func (m *memStock) ledger(ingredient uuid.UUID) int64 {
	var sum int64
	for _, mv := range m.movements {
		if mv.IngredientID == ingredient {
			sum += mv.Qty
		}
	}
	return sum
}

type fixedCatalog struct{ labels catalog.Labels }

func (c fixedCatalog) Labels(context.Context, uuid.UUID) (catalog.Labels, error) {
	return c.labels, nil
}

type caller struct {
	roles []identity.Role
	user  uuid.UUID
}

func (c *caller) Principal(context.Context) (identity.Principal, error) {
	return identity.Principal{AuthUserID: c.user, TenantID: tenant, Roles: c.roles}, nil
}

type directTx struct{}

func (directTx) Tx(ctx context.Context, fn func(ctx context.Context) error) error { return fn(ctx) }

type pantry struct {
	repo       *memStock
	caller     *caller
	clock      *clock.Fake
	service    *inventory.Service
	reader     *inventory.Reader
	catalog    catalog.Labels
	flour, egg uuid.UUID
	cream      uuid.UUID // always bought fresh
}

func (p *pantry) labels() catalog.Labels { return p.catalog }

func newPantry() *pantry {
	p := &pantry{repo: newMemStock(), caller: &caller{roles: []identity.Role{identity.RoleKitchen}, user: uuid.New()}, clock: clock.NewFake(wib(6, 10, 0)), flour: uuid.New(), egg: uuid.New(), cream: uuid.New()}
	months, days := int32(180), int32(14)
	p.catalog = catalog.Labels{Ingredients: map[uuid.UUID]catalog.Ingredient{
		p.flour: {ID: p.flour, Name: "Tepung", BaseUnit: catalog.Gram, ShelfLifeDays: &months, LeftoverPolicy: catalog.LeftoverAuto},
		p.egg:   {ID: p.egg, Name: "Telur", BaseUnit: catalog.Piece, Perishable: true, ShelfLifeDays: &days, LeftoverPolicy: catalog.LeftoverConfirm},
		p.cream: {ID: p.cream, Name: "Krim segar", BaseUnit: catalog.Millilitre, Perishable: true, ShelfLifeDays: &days, LeftoverPolicy: catalog.LeftoverNever},
	}}
	cat := fixedCatalog{labels: p.catalog}
	p.service = inventory.NewService(inventory.ServiceDeps{Repo: p.repo, Catalog: cat, Principals: p.caller, Tx: directTx{}, Clock: p.clock})
	p.reader = inventory.NewReader(p.repo, cat, p.clock)
	return p
}

func (p *pantry) receive(t *testing.T, ingredient uuid.UUID, qty int64) inventory.Lot {
	t.Helper()
	l, err := p.service.Receive(t.Context(), inventory.ReceiveInput{IdempotencyKey: uuid.New(), IngredientID: ingredient, Qty: qty})
	if err != nil {
		t.Fatalf("Receive(%d) error = %v", qty, err)
	}
	p.clock.Advance(time.Minute) // lots keep a received order
	return l
}

// countOf is a count entered once, with its own key.
func countOf(ingredient uuid.UUID, actual int64, reason string) inventory.CountInput {
	return inventory.CountInput{IngredientID: ingredient, Actual: actual, Reason: reason, IdempotencyKey: uuid.New()}
}

func fieldError(err error, field string) string {
	var v *apperr.ValidationError
	if errors.As(err, &v) {
		return v.Fields[field]
	}
	return ""
}

func TestReceive(t *testing.T) {
	p := newPantry()

	l := p.receive(t, p.egg, 30)

	if l.Balance != 30 || l.Status != inventory.LotAvailable || l.Source != inventory.SourceManual || !l.ReceivedAt.Equal(wib(6, 10, 0)) ||
		l.ExpiresAt == nil || !l.ExpiresAt.Equal(wib(20, 10, 0)) {
		t.Errorf("lot = %+v, want 30 eggs, expiring after their 14-day shelf life", l)
	}
	if a := p.repo.audits; len(a) != 1 || a[0].Action != "inventory.stock.received" || a[0].Reason != "Belanja masuk" || a[0].ActorID != p.caller.user {
		t.Errorf("audit = %+v", a)
	}
	if e := p.repo.events; len(e) != 1 || e[0].Type != "inventory.stock_changed" {
		t.Errorf("events = %+v, want the stock changed", e)
	}
	if !slices.Equal(p.repo.locks, []uuid.UUID{p.egg}) {
		t.Errorf("locks = %v, want the egg's stock locked", p.repo.locks)
	}
}

func TestReceive_Rejects(t *testing.T) {
	p := newPantry()
	now := p.clock.Now()
	before := now.Add(-time.Hour)
	for field, in := range map[string]inventory.ReceiveInput{
		"ingredient_id": {IdempotencyKey: uuid.New(), IngredientID: uuid.New(), Qty: 1},
		"qty":           {IdempotencyKey: uuid.New(), IngredientID: p.flour},
		"received_at":   {IdempotencyKey: uuid.New(), IngredientID: p.flour, Qty: 1, ReceivedAt: now.Add(time.Hour)},
		"expires_at":    {IdempotencyKey: uuid.New(), IngredientID: p.flour, Qty: 1, ExpiresAt: &before},
		"note":          {IdempotencyKey: uuid.New(), IngredientID: p.flour, Qty: 1, Note: strings.Repeat("x", 501)},
	} {
		if _, err := p.service.Receive(t.Context(), in); fieldError(err, field) == "" {
			t.Errorf("Receive(%+v) error = %v, want a message on %s", in, err, field)
		}
	}
	if _, err := p.service.Receive(t.Context(), inventory.ReceiveInput{IdempotencyKey: uuid.New(), IngredientID: p.flour, Qty: 1, ReceivedAt: now.Add(-31 * 24 * time.Hour)}); fieldError(err, "received_at") == "" {
		t.Errorf("a delivery 31 days back: error = %v", err)
	}
	if len(p.repo.movements) != 0 {
		t.Error("a refused delivery reached the ledger")
	}
}

// "Masih bagus" lets eggs count for 24 hours; "Buang" empties the lot into
// the ledger as waste.
func TestCheck(t *testing.T) {
	p := newPantry()
	eggs := p.receive(t, p.egg, 12)
	date := clock.DateOf(p.clock.Now()).AddDays(1)
	usable := func() int64 {
		got, _ := p.reader.Usable(t.Context(), tenant, date, []uuid.UUID{p.egg})
		return got[p.egg].Total()
	}
	// Fresh from the shop, the eggs count as checked on arrival.
	if usable() != 12 {
		t.Fatalf("fresh eggs count %d, want 12", usable())
	}
	p.clock.Advance(24*time.Hour + time.Minute)
	if usable() != 0 {
		t.Fatal("eggs a day old count without a new check")
	}

	if _, err := p.service.Check(t.Context(), eggs.ID, inventory.CheckInput{OK: true}); err != nil {
		t.Fatal(err)
	}
	if usable() != 12 {
		t.Errorf("checked eggs count %d, want 12", usable())
	}
	p.clock.Advance(24*time.Hour + time.Minute)
	if usable() != 0 {
		t.Error("eggs checked a day ago still count")
	}

	l, err := p.service.Check(t.Context(), eggs.ID, inventory.CheckInput{Reason: inventory.DiscardSmell, Note: "baunya aneh"})
	if err != nil {
		t.Fatal(err)
	}
	if l.Balance != 0 || l.Status != inventory.LotDiscarded {
		t.Errorf("lot = %+v, want nothing left, discarded", l)
	}
	w := p.repo.movements[len(p.repo.movements)-1]
	if w.Kind != inventory.MoveWaste || w.Qty != -12 || w.Reason != "bau: baunya aneh" {
		t.Errorf("waste = %+v", w)
	}
	if a := p.repo.audits[len(p.repo.audits)-1]; a.Action != "inventory.stock.discarded" || a.Reason != "bau: baunya aneh" {
		t.Errorf("audit = %+v", a)
	}
	var pe *apperr.PreconditionError
	if _, err := p.service.Check(t.Context(), eggs.ID, inventory.CheckInput{OK: true}); !errors.As(err, &pe) || pe.Reason != "lot_empty" {
		t.Errorf("checking a discarded lot: error = %v, want lot_empty", err)
	}
}

func TestCheck_Rejects(t *testing.T) {
	p := newPantry()
	eggs := p.receive(t, p.egg, 6)
	if _, err := p.service.Check(t.Context(), eggs.ID, inventory.CheckInput{}); fieldError(err, "reason") == "" {
		t.Errorf("Buang without a reason: error = %v", err)
	}
	if _, err := p.service.Check(t.Context(), eggs.ID, inventory.CheckInput{Reason: inventory.DiscardOther}); fieldError(err, "note") == "" {
		t.Errorf("Buang for another reason without a note: error = %v", err)
	}
	if _, err := p.service.Check(t.Context(), uuid.New(), inventory.CheckInput{OK: true}); !errors.Is(err, apperr.ErrNotFound) {
		t.Errorf("unknown lot: error = %v, want ErrNotFound", err)
	}

	p.clock.Advance(15 * 24 * time.Hour) // past the eggs' 14 days
	var pe *apperr.PreconditionError
	if _, err := p.service.Check(t.Context(), eggs.ID, inventory.CheckInput{OK: true}); !errors.As(err, &pe) || pe.Reason != "lot_expired" {
		t.Errorf("passing expired eggs: error = %v, want lot_expired", err)
	}
	if _, err := p.service.Check(t.Context(), eggs.ID, inventory.CheckInput{Reason: inventory.DiscardExpired}); err != nil {
		t.Errorf("throwing expired eggs away: error = %v", err)
	}
}

// A count below the ledger comes out of the oldest lots first; above it
// goes into the newest available lot.
func TestCount(t *testing.T) {
	p := newPantry()
	old, mid, fresh := p.receive(t, p.flour, 300), p.receive(t, p.flour, 500), p.receive(t, p.flour, 1000)

	st, err := p.service.Count(t.Context(), countOf(p.flour, 1200, "Stok opname akhir pekan"))

	if err != nil {
		t.Fatal(err)
	}
	if st.Total != 1200 || p.repo.ledger(p.flour) != 1200 {
		t.Errorf("total = %d (ledger %d), want 1,200", st.Total, p.repo.ledger(p.flour))
	}
	got := map[uuid.UUID]int64{}
	for _, l := range st.Lots {
		got[l.ID] = l.Balance
	}
	if _, ok := got[old.ID]; ok || got[mid.ID] != 200 || got[fresh.ID] != 1000 {
		t.Errorf("lots = %v, want the oldest emptied, 200 left of the next, the newest untouched", got)
	}
	if l, _ := p.repo.GetLot(t.Context(), tenant, old.ID); l.Status != inventory.LotExhausted {
		t.Errorf("oldest lot = %s, want exhausted", l.Status)
	}
	if a := p.repo.audits[len(p.repo.audits)-1]; a.Action != "inventory.stock.counted" || a.Reason != "Stok opname akhir pekan" {
		t.Errorf("audit = %+v", a)
	}

	st, err = p.service.Count(t.Context(), countOf(p.flour, 1500, "Salah hitung kemarin"))
	if err != nil || st.Total != 1500 {
		t.Fatalf("Count(1500) = %+v, %v", st, err)
	}
	if l, _ := p.repo.GetLot(t.Context(), tenant, fresh.ID); l.Balance != 1300 {
		t.Errorf("newest lot = %d, want the 300 more there", l.Balance)
	}

	audits := len(p.repo.audits)
	if _, err := p.service.Count(t.Context(), countOf(p.flour, 1500, "Sama")); err != nil || len(p.repo.audits) != audits {
		t.Errorf("counting what is recorded: %v, %d new audits; want nothing", err, len(p.repo.audits)-audits)
	}
}

// Counting stock that is not recorded at all opens an adjustment lot.
func TestCount_FromNothing(t *testing.T) {
	p := newPantry()

	st, err := p.service.Count(t.Context(), countOf(p.egg, 8, "Ternyata masih ada"))

	if err != nil || st.Total != 8 || len(st.Lots) != 1 || st.Lots[0].Source != inventory.SourceAdjustment || st.Lots[0].ExpiresAt == nil {
		t.Errorf("Count() = %+v, %v; want one adjustment lot of 8 with an expiry", st, err)
	}
	if _, err := p.service.Count(t.Context(), countOf(p.egg, -1, "x")); fieldError(err, "actual_qty") == "" {
		t.Errorf("negative count: error = %v", err)
	}
	if _, err := p.service.Count(t.Context(), countOf(p.egg, 1, " ")); fieldError(err, "reason") == "" {
		t.Errorf("count without a reason: error = %v", err)
	}
}

// A retry from the PWA's offline queue has no second effect (#45): the same
// delivery gives the first lot back, and the same count changes nothing
// again, even after production used some of the stock in between.
func TestRetry_HasNoSecondEffect(t *testing.T) {
	p := newPantry()
	ctx := t.Context()
	delivery := inventory.ReceiveInput{IdempotencyKey: uuid.New(), IngredientID: p.flour, Qty: 1000, Note: "Toko Sinar"}
	first, err := p.service.Receive(ctx, delivery)
	if err != nil {
		t.Fatal(err)
	}
	p.clock.Advance(10 * time.Minute) // the retry arrives later; received_at is still unset

	again, err := p.service.Receive(ctx, delivery)

	if err != nil || again.ID != first.ID || again.Balance != 1000 {
		t.Errorf("retried Receive() = %+v, %v; want the first lot, %s", again, err, first.ID)
	}
	if len(p.repo.lots) != 1 || len(p.repo.movements) != 1 || len(p.repo.audits) != 1 || len(p.repo.events) != 1 {
		t.Errorf("after a retried delivery: %d lots, %d movements, %d audits, %d events; want one of each",
			len(p.repo.lots), len(p.repo.movements), len(p.repo.audits), len(p.repo.events))
	}

	count := countOf(p.flour, 800, "Tumpah")
	if st, err := p.service.Count(ctx, count); err != nil || st.Total != 800 {
		t.Fatalf("Count(800) = %+v, %v", st, err)
	}
	if _, err := inventory.NewConsumer(p.repo, fixedCatalog{labels: p.labels()}).Consume(ctx, tenant, uuid.New(), clock.DateOf(p.clock.Now()), []inventory.Use{{IngredientID: p.flour, Qty: 300}}, p.caller.user, p.clock.Now()); err != nil {
		t.Fatal(err)
	}

	st, err := p.service.Count(ctx, count)

	if err != nil || st.Total != 500 || p.repo.ledger(p.flour) != 500 {
		t.Errorf("retried Count() = %+v, %v (ledger %d); want the 500 left after production, not 800 again", st, err, p.repo.ledger(p.flour))
	}
	if len(p.repo.audits) != 2 {
		t.Errorf("%d audits, want the delivery and one count", len(p.repo.audits))
	}
}

// A key sent again with other fields is a client bug, refused rather than
// answered with the first result.
func TestRetry_KeyReusedForOtherFields(t *testing.T) {
	p := newPantry()
	ctx := t.Context()
	key := uuid.New()
	if _, err := p.service.Receive(ctx, inventory.ReceiveInput{IdempotencyKey: key, IngredientID: p.flour, Qty: 1000}); err != nil {
		t.Fatal(err)
	}

	_, err := p.service.Receive(ctx, inventory.ReceiveInput{IdempotencyKey: key, IngredientID: p.flour, Qty: 2000})

	if !errors.Is(err, inventory.ErrKeyReused) {
		t.Errorf("same key, other qty: error = %v, want %v", err, inventory.ErrKeyReused)
	}
	if len(p.repo.lots) != 1 {
		t.Errorf("%d lots, want the first only", len(p.repo.lots))
	}

	count := countOf(p.flour, 800, "Tumpah")
	if _, err := p.service.Count(ctx, count); err != nil {
		t.Fatal(err)
	}
	count.Actual = 700
	if _, err := p.service.Count(ctx, count); !errors.Is(err, inventory.ErrKeyReused) {
		t.Errorf("same key, other count: error = %v, want %v", err, inventory.ErrKeyReused)
	}
	if p.repo.ledger(p.flour) != 800 {
		t.Errorf("ledger = %d, want the first count's 800", p.repo.ledger(p.flour))
	}
}

// A retry is answered before the request is checked against the clock or
// the catalog: one arriving after the eggs' expiry, more than 30 days after
// a back-dated delivery, or after the ingredient was removed still gets the
// first result, not an error the queue cannot get past.
func TestRetry_LateStillGetsTheFirstResult(t *testing.T) {
	p := newPantry()
	ctx := t.Context()
	tomorrow := p.clock.Now().Add(24 * time.Hour)
	eggs := inventory.ReceiveInput{IdempotencyKey: uuid.New(), IngredientID: p.egg, Qty: 30, ExpiresAt: &tomorrow}
	first, err := p.service.Receive(ctx, eggs)
	if err != nil {
		t.Fatal(err)
	}
	backdated := inventory.ReceiveInput{IdempotencyKey: uuid.New(), IngredientID: p.flour, Qty: 1000, ReceivedAt: p.clock.Now().Add(-29 * 24 * time.Hour)}
	old, err := p.service.Receive(ctx, backdated)
	if err != nil {
		t.Fatal(err)
	}
	count := countOf(p.flour, 800, "Opname")
	if _, err := p.service.Count(ctx, count); err != nil {
		t.Fatal(err)
	}
	p.clock.Advance(3 * 24 * time.Hour)

	if l, err := p.service.Receive(ctx, eggs); err != nil || l.ID != first.ID {
		t.Errorf("retry after the expiry = %+v, %v; want the first lot", l, err)
	}
	if l, err := p.service.Receive(ctx, backdated); err != nil || l.ID != old.ID {
		t.Errorf("retry 32 days after the delivery = %+v, %v; want the first lot", l, err)
	}
	delete(p.catalog.Ingredients, p.flour)
	if _, err := p.service.Count(ctx, count); err != nil {
		t.Errorf("retried count of a removed ingredient: error = %v, want none", err)
	}
	if len(p.repo.lots) != 2 || len(p.repo.audits) != 3 {
		t.Errorf("%d lots, %d audits; want 2 and 3", len(p.repo.lots), len(p.repo.audits))
	}
}

// A key someone else used is not theirs to retry.
func TestRetry_KeyOfAnotherPerson(t *testing.T) {
	p := newPantry()
	ctx := t.Context()
	delivery := inventory.ReceiveInput{IdempotencyKey: uuid.New(), IngredientID: p.flour, Qty: 1000}
	if _, err := p.service.Receive(ctx, delivery); err != nil {
		t.Fatal(err)
	}
	p.caller.user = uuid.New()

	if _, err := p.service.Receive(ctx, delivery); !errors.Is(err, inventory.ErrKeyReused) {
		t.Errorf("another person's key: error = %v, want %v", err, inventory.ErrKeyReused)
	}
}

// A key belongs to one RPC, and every change needs one.
func TestRetry_KeyPerRPCAndRequired(t *testing.T) {
	p := newPantry()
	ctx := t.Context()
	key := uuid.New()
	if _, err := p.service.Receive(ctx, inventory.ReceiveInput{IdempotencyKey: key, IngredientID: p.flour, Qty: 1000}); err != nil {
		t.Fatal(err)
	}
	if st, err := p.service.Count(ctx, inventory.CountInput{IdempotencyKey: key, IngredientID: p.flour, Actual: 900, Reason: "Opname"}); err != nil || st.Total != 900 {
		t.Errorf("a count with the delivery's key = %+v, %v; want it counted", st, err)
	}

	if _, err := p.service.Receive(ctx, inventory.ReceiveInput{IngredientID: p.flour, Qty: 1}); fieldError(err, "idempotency_key") == "" {
		t.Errorf("Receive() without a key: error = %v", err)
	}
	if _, err := p.service.Count(ctx, inventory.CountInput{IngredientID: p.flour, Actual: 1, Reason: "x"}); fieldError(err, "idempotency_key") == "" {
		t.Errorf("Count() without a key: error = %v", err)
	}
}

func TestLotsToCheck(t *testing.T) {
	p := newPantry()
	eggs := p.receive(t, p.egg, 12)
	p.receive(t, p.flour, 1000) // flour needs no check
	if got, _ := p.service.LotsToCheck(t.Context()); len(got) != 0 {
		t.Fatalf("LotsToCheck() = %+v, want nothing: the eggs are fresh", got)
	}
	p.clock.Advance(25 * time.Hour)
	checked := p.receive(t, p.egg, 6) // a new delivery, fresh again

	got, err := p.service.LotsToCheck(t.Context())

	if err != nil || len(got) != 1 || got[0].ID != eggs.ID || got[0].IngredientName != "Telur" || got[0].Expired {
		t.Fatalf("LotsToCheck() = %+v, %v; want the day-old eggs only", got, err)
	}
	if got[0].ID == checked.ID {
		t.Error("the fresh delivery needs a check")
	}
	p.clock.Advance(15 * 24 * time.Hour) // past the eggs' 14 days, not the flour's 180
	got, _ = p.service.LotsToCheck(t.Context())
	if len(got) != 2 || !got[0].Expired || !got[1].Expired {
		t.Errorf("after expiry: %+v, want both egg lots, expired, and no flour", got)
	}
}

// Of an ingredient always bought fresh, only lots ordered for a batch still
// to come need a look once their check on arrival is a day old: leftovers of
// an earlier batch, and what was bought without an order, count for no
// batch whatever a check says.
func TestLotsToCheck_FreshForUpcomingBatches(t *testing.T) {
	p := newPantry()
	today := clock.DateOf(p.clock.Now())
	arrived := p.clock.Now().Add(-25 * time.Hour)
	receiver := inventory.NewReceiver(p.repo, fixedCatalog{labels: p.labels()})
	var lots []inventory.Lot
	for _, d := range []clock.Date{today.AddDays(-1), today, today.AddDays(1)} {
		l, err := receiver.ReceiveOrdered(t.Context(), tenant,
			inventory.Delivery{IngredientID: p.cream, Qty: 100, ReceivedAt: arrived, ProcurementItemID: uuid.New(), BatchDate: d}, p.caller.user, p.clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		lots = append(lots, l)
	}
	p.receive(t, p.cream, 50)
	p.clock.Advance(24 * time.Hour) // the manual one is a day old too

	got, err := p.service.LotsToCheck(t.Context())

	var ids []uuid.UUID
	for _, l := range got {
		ids = append(ids, l.ID)
	}
	if err != nil || len(ids) != 1 || ids[0] != lots[2].ID {
		t.Errorf("LotsToCheck() = %v, %v; want tomorrow's cream only (today's day passed meanwhile)", ids, err)
	}
}

// More cream found in a count is a leftover: it never joins the lot
// ordered for Thursday, whose 400 ml stay Thursday's own.
func TestCount_FreshSurplusIsALeftover(t *testing.T) {
	p := newPantry()
	thursday := clock.DateOf(p.clock.Now()).AddDays(1)
	l, err := inventory.NewReceiver(p.repo, fixedCatalog{labels: p.labels()}).ReceiveOrdered(t.Context(), tenant,
		inventory.Delivery{IngredientID: p.cream, Qty: 400, ReceivedAt: p.clock.Now(), ProcurementItemID: uuid.New(), BatchDate: thursday}, p.caller.user, p.clock.Now())
	if err != nil {
		t.Fatal(err)
	}

	if _, err := p.service.Count(t.Context(), countOf(p.cream, 500, "Ada sisa krim di kulkas")); err != nil {
		t.Fatal(err)
	}

	got, _ := p.repo.GetLot(t.Context(), tenant, l.ID)
	usable, _ := p.reader.Usable(t.Context(), tenant, thursday, []uuid.UUID{p.cream})
	if got.Balance != 400 || usable[p.cream] != (inventory.Count{Own: 400}) || p.repo.ledger(p.cream) != 500 {
		t.Errorf("Thursday's lot %d, Thursday counts %+v, ledger %d; want 400 ml its own and the 100 ml found apart", got.Balance, usable[p.cream], p.repo.ledger(p.cream))
	}
}

func TestService_Roles(t *testing.T) {
	p := newPantry()
	p.caller.roles = nil
	if _, err := p.service.Stock(t.Context()); !errors.Is(err, apperr.ErrForbidden) {
		t.Errorf("customer Stock() error = %v, want ErrForbidden", err)
	}
	if _, err := p.service.Receive(t.Context(), inventory.ReceiveInput{IdempotencyKey: uuid.New(), IngredientID: p.flour, Qty: 1}); !errors.Is(err, apperr.ErrForbidden) {
		t.Errorf("customer Receive() error = %v, want ErrForbidden", err)
	}
	p.caller.roles = []identity.Role{identity.RoleOwner}
	if _, err := p.service.Stock(t.Context()); err != nil {
		t.Errorf("owner Stock() error = %v", err)
	}
}

func TestReader_ExpireLots(t *testing.T) {
	p := newPantry()
	eggs := p.receive(t, p.egg, 12)
	p.receive(t, p.flour, 1000)
	p.clock.Advance(15 * 24 * time.Hour)

	n, err := p.reader.ExpireLots(t.Context(), tenant)

	if err != nil || n != 1 {
		t.Errorf("ExpireLots() = %d, %v; want the eggs", n, err)
	}
	if l, _ := p.repo.GetLot(t.Context(), tenant, eggs.ID); l.Status != inventory.LotExpired || l.Balance != 12 {
		t.Errorf("eggs = %+v, want expired, still in the ledger until thrown away", l)
	}
	if n, _ := p.reader.ExpireLots(t.Context(), tenant); n != 0 {
		t.Errorf("second run expired %d, want 0", n)
	}
}

// Whatever the kitchen does, a lot never goes below zero, what the stock
// shows is the sum of the ledger, and a count leaves exactly what was
// counted.
func TestProperty_StockIsTheLedger(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p := newPantry()
		for range rapid.IntRange(1, 25).Draw(rt, "steps") {
			ing := rapid.SampledFrom([]uuid.UUID{p.flour, p.egg}).Draw(rt, "ingredient")
			switch rapid.IntRange(0, 3).Draw(rt, "action") {
			case 0:
				_, _ = p.service.Receive(t.Context(), inventory.ReceiveInput{IdempotencyKey: uuid.New(), IngredientID: ing, Qty: rapid.Int64Range(1, 2000).Draw(rt, "qty")})
				p.clock.Advance(time.Minute)
			case 1:
				actual := rapid.Int64Range(0, 3000).Draw(rt, "actual")
				if st, err := p.service.Count(t.Context(), countOf(ing, actual, "opname")); err == nil && st.Total != actual {
					rt.Fatalf("count to %d left %d", actual, st.Total)
				}
			case 2:
				lots, _ := p.repo.Lots(t.Context(), tenant, []uuid.UUID{ing}, []inventory.LotStatus{inventory.LotAvailable, inventory.LotExpired})
				if len(lots) > 0 {
					l := rapid.SampledFrom(lots).Draw(rt, "lot")
					_, _ = p.service.Check(t.Context(), l.ID, inventory.CheckInput{OK: rapid.Bool().Draw(rt, "ok"), Reason: inventory.DiscardMold})
				}
			case 3:
				p.clock.Advance(rapid.SampledFrom([]time.Duration{time.Hour, 3 * 24 * time.Hour, 20 * 24 * time.Hour}).Draw(rt, "wait"))
				_, _ = p.reader.ExpireLots(t.Context(), tenant)
			}
			stock, err := p.service.Stock(t.Context())
			if err != nil {
				rt.Fatal(err)
			}
			for _, st := range stock {
				if st.Total != p.repo.ledger(st.IngredientID) {
					rt.Fatalf("%s shows %d, ledger holds %d", st.Name, st.Total, p.repo.ledger(st.IngredientID))
				}
				if st.UsableToday > st.Total {
					rt.Fatalf("%s: %d usable of %d", st.Name, st.UsableToday, st.Total)
				}
			}
			for _, l := range p.repo.lots {
				if b := p.repo.view(l).Balance; b < 0 {
					rt.Fatalf("lot %s went to %d", l.ID, b)
				}
			}
		}
	})
}

// A finished batch takes its flour from the oldest lot first, empties the
// lots it uses up, and reports what the ledger lacked instead of going
// below zero; expired lots are never used.
func TestConsumer_FIFO(t *testing.T) {
	p := newPantry()
	old, fresh := p.receive(t, p.flour, 300), p.receive(t, p.flour, 1000)
	eggs := p.receive(t, p.egg, 4)
	p.clock.Advance(15 * 24 * time.Hour) // the eggs expire; the flour keeps
	if _, err := p.reader.ExpireLots(t.Context(), tenant); err != nil {
		t.Fatal(err)
	}
	batch, cook := uuid.New(), uuid.New()
	events := len(p.repo.events)

	used, err := inventory.NewConsumer(p.repo, fixedCatalog{labels: p.labels()}).Consume(t.Context(), tenant, batch, clock.DateOf(p.clock.Now()),
		[]inventory.Use{{IngredientID: p.flour, Qty: 800}, {IngredientID: p.egg, Qty: 6}}, cook, p.clock.Now())

	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]inventory.Used{}
	for _, u := range used {
		got[u.IngredientID] = u
	}
	if f := got[p.flour]; f.Consumed != 800 || f.Missing != 0 {
		t.Errorf("flour = %+v, want 800 taken", f)
	}
	if e := got[p.egg]; e.Consumed != 0 || e.Missing != 6 {
		t.Errorf("eggs = %+v, want none taken from the expired lot and 6 missing", e)
	}
	if l, _ := p.repo.GetLot(t.Context(), tenant, old.ID); l.Balance != 0 || l.Status != inventory.LotExhausted {
		t.Errorf("oldest flour = %+v, want emptied first", l)
	}
	if l, _ := p.repo.GetLot(t.Context(), tenant, fresh.ID); l.Balance != 500 {
		t.Errorf("newer flour = %d, want 500 left", l.Balance)
	}
	if l, _ := p.repo.GetLot(t.Context(), tenant, eggs.ID); l.Balance != 4 {
		t.Errorf("expired eggs = %d, want untouched", l.Balance)
	}
	for _, m := range p.repo.movements[len(p.repo.movements)-2:] {
		if m.Kind != inventory.MoveConsume || m.BatchID == nil || *m.BatchID != batch || m.ActorID != cook {
			t.Errorf("movement = %+v, want a consume for the batch by the cook", m)
		}
	}
	if len(p.repo.events) != events+1 || p.repo.events[len(p.repo.events)-1].Type != "inventory.stock_changed" {
		t.Errorf("events = %+v, want one stock change", p.repo.events[events:])
	}
}

// Ingredients lock in id order whatever order the uses come in, so two
// consumptions never wait on each other in a circle.
func TestConsumer_LocksInIDOrder(t *testing.T) {
	p := newPantry()
	p.receive(t, p.flour, 100)
	p.receive(t, p.egg, 10)
	p.repo.locks = nil

	_, err := inventory.NewConsumer(p.repo, fixedCatalog{labels: p.labels()}).Consume(t.Context(), tenant, uuid.New(), clock.DateOf(p.clock.Now()),
		[]inventory.Use{{IngredientID: p.egg, Qty: 1}, {IngredientID: p.flour, Qty: 1}}, uuid.New(), p.clock.Now())

	if err != nil {
		t.Fatal(err)
	}
	want := []uuid.UUID{p.flour, p.egg}
	if slices.Compare(p.egg[:], p.flour[:]) < 0 {
		want = []uuid.UUID{p.egg, p.flour}
	}
	if !slices.Equal(p.repo.locks, want) {
		t.Errorf("locks = %v, want %v", p.repo.locks, want)
	}
}

// Of an ingredient always bought fresh, a finished batch takes the lots
// ordered for it first, then what no batch counts on, and Friday's cream
// that came early last. Flour keeps strict FIFO: the old lot
// goes before the one ordered for the batch.
func TestConsumer_FreshForTheBatchFirst(t *testing.T) {
	p := newPantry()
	thursday, friday := clock.Date{Year: 2026, Month: time.October, Day: 8}, clock.Date{Year: 2026, Month: time.October, Day: 9}
	receiver := inventory.NewReceiver(p.repo, fixedCatalog{labels: p.labels()})
	deliver := func(ing uuid.UUID, qty int64, date clock.Date) inventory.Lot {
		t.Helper()
		l, err := receiver.ReceiveOrdered(t.Context(), tenant,
			inventory.Delivery{IngredientID: ing, Qty: qty, ReceivedAt: p.clock.Now(), ProcurementItemID: uuid.New(), BatchDate: date}, p.caller.user, p.clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		p.clock.Advance(time.Minute)
		return l
	}
	fridayCream, thursdayCream := deliver(p.cream, 500, friday), deliver(p.cream, 400, thursday)
	leftover := p.receive(t, p.cream, 30) // bought without an order: no batch counts on it
	oldFlour := p.receive(t, p.flour, 300)
	thursdayFlour := deliver(p.flour, 1000, thursday)

	_, err := inventory.NewConsumer(p.repo, fixedCatalog{labels: p.labels()}).Consume(t.Context(), tenant, uuid.New(), thursday,
		[]inventory.Use{{IngredientID: p.cream, Qty: 450}, {IngredientID: p.flour, Qty: 800}}, p.caller.user, p.clock.Now())

	if err != nil {
		t.Fatal(err)
	}
	balance := func(l inventory.Lot) int64 {
		got, _ := p.repo.GetLot(t.Context(), tenant, l.ID)
		return got.Balance
	}
	if balance(thursdayCream) != 0 || balance(leftover) != 0 || balance(fridayCream) != 480 {
		t.Errorf("cream: Thursday's lot %d, the leftover %d, Friday's %d; want Thursday's and the leftover used up, then 20 ml of Friday's",
			balance(thursdayCream), balance(leftover), balance(fridayCream))
	}
	if balance(oldFlour) != 0 || balance(thursdayFlour) != 500 {
		t.Errorf("flour: old lot %d, Thursday's %d; want the old one first", balance(oldFlour), balance(thursdayFlour))
	}
}

// A delivery for an order becomes a procurement lot linked to its item and
// to the batch it was ordered for; a perishable one counts as checked on
// arrival.
func TestReceiver_ReceiveOrdered(t *testing.T) {
	p := newPantry()
	item, cook := uuid.New(), uuid.New()
	received, thursday := p.clock.Now().Add(-time.Hour), clock.Date{Year: 2026, Month: time.October, Day: 8}

	l, err := inventory.NewReceiver(p.repo, fixedCatalog{labels: p.labels()}).ReceiveOrdered(t.Context(), tenant,
		inventory.Delivery{IngredientID: p.egg, Qty: 30, ReceivedAt: received, ProcurementItemID: item, BatchDate: thursday}, cook, p.clock.Now())

	if err != nil {
		t.Fatal(err)
	}
	if l.Source != inventory.SourceProcurement || l.ProcurementItemID == nil || *l.ProcurementItemID != item || l.Balance != 30 ||
		l.LastOKAt == nil || !l.LastOKAt.Equal(received) || l.ExpiresAt == nil || !l.ExpiresAt.Equal(received.AddDate(0, 0, 14)) ||
		l.BatchDate == nil || *l.BatchDate != thursday {
		t.Errorf("lot = %+v, want 30 eggs from Thursday's order, checked on arrival, expiring in 14 days", l)
	}
	if a := p.repo.audits[len(p.repo.audits)-1]; a.Action != "inventory.stock.received" || a.ActorID != cook || a.Reason != "Diterima dari pesanan pembelian" ||
		a.After.(map[string]any)["batch_date"] != "2026-10-08" {
		t.Errorf("audit = %+v", a)
	}
	if _, err := inventory.NewReceiver(p.repo, fixedCatalog{labels: p.labels()}).ReceiveOrdered(t.Context(), tenant,
		inventory.Delivery{IngredientID: p.egg, Qty: 0, ReceivedAt: received, ProcurementItemID: item}, cook, p.clock.Now()); err == nil {
		t.Error("an empty delivery was received")
	}
}
