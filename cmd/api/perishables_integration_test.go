//go:build integration

package main

import (
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	aggregationv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/aggregation/v1"
	catalogv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/catalog/v1"
	inventoryv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/inventory/v1"
	ordersv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/orders/v1"
	procurementv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/procurement/v1"
	"github.com/Zefanrakh/kue-preorder/internal/catalog"
	catalogpg "github.com/Zefanrakh/kue-preorder/internal/catalog/postgres"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
	"github.com/Zefanrakh/kue-preorder/internal/recipe"
)

// withPerishables adds to the dough, per portion, 10 g of butter
// (perishable, checked, four days' shelf life) and 5 ml of fresh cream
// (always bought fresh, in 1 L cartons from Toko Sinar). It returns both.
func (w *wired) withPerishables(t *testing.T, dough uuid.UUID) (butter, cream uuid.UUID) {
	t.Helper()
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	repo := catalogpg.NewRepository(w.d)
	at := wib(5, 9, 0)
	shelf := int32(4)
	b, err := repo.CreateIngredient(ctx, tenant, catalog.IngredientInput{
		Name: "Butter", BaseUnit: catalog.Gram, Perishable: true, ShelfLifeDays: &shelf, LeftoverPolicy: catalog.LeftoverConfirm,
	}, at)
	noErr(t, err)
	c, err := repo.CreateIngredient(ctx, tenant, catalog.IngredientInput{
		Name: "Krim segar", BaseUnit: catalog.Millilitre, Perishable: true, LeftoverPolicy: catalog.LeftoverNever,
	}, at)
	noErr(t, err)
	for ingredient, perPortion := range map[uuid.UUID]float64{b.ID: 10, c.ID: 5} {
		m, err := recipe.NewAffine(0, perPortion)
		noErr(t, err)
		params, err := recipe.Params(m)
		noErr(t, err)
		_, err = repo.SetRecipeLine(ctx, tenant, catalog.RecipeLineWrite{ComponentID: dough, IngredientID: ingredient, ModelType: recipe.Affine, Params: params, WasteFactor: 1}, at)
		noErr(t, err)
	}
	suppliers, err := repo.ListSuppliers(ctx, tenant)
	noErr(t, err)
	p, err := repo.CreatePack(ctx, tenant, c.ID, catalog.PackInput{SupplierID: suppliers[0].ID, Size: 1000, Unit: "karton 1 L"}, at)
	noErr(t, err)
	_, err = repo.SetDefaultPack(ctx, tenant, p.ID, at)
	noErr(t, err)
	return b.ID, c.ID
}

// Moving Thursday's order to Saturday, the owner is warned that the butter
// Thursday counts on expires on Friday, and that the fresh cream ordered
// for Thursday counts for no other day, before and after it arrives. Flour
// keeps, and warns of nothing. Over HTTP, through every real repository.
func TestReschedule_PreviewWarnsOfPerishables(t *testing.T) {
	w := newWired(t)
	ctx := t.Context()
	dough, _ := w.withRecipe(t)
	butter, cream := w.withPerishables(t, dough)
	owner, _ := w.staff(t, "owner")
	thursday := w.confirmed(t, owner, 8) // 20 donuts: 200 g of butter, 100 ml of cream
	// Monday 10.00, checked as it arrives, good until Friday 10.00.
	_, err := w.inventory(t, "kitchen").ReceiveStock(ctx, connect.NewRequest(&inventoryv1.ReceiveStockRequest{IdempotencyKey: uuid.NewString(), IngredientId: butter.String(), Qty: 300}))
	noErr(t, err)
	_, err = w.batches(t, "kitchen").RecomputeBatch(ctx, connect.NewRequest(&aggregationv1.RecomputeBatchRequest{Date: "2026-10-08"}))
	noErr(t, err)
	buying := w.procurement(t, "kitchen")
	created, err := buying.CreateOrder(ctx, connect.NewRequest(&procurementv1.CreateOrderRequest{Date: "2026-10-08", SupplierId: w.flourLine(t).GetPack().GetSupplierId()}))
	noErr(t, err)
	preview := func() []*ordersv1.PerishableRisk {
		t.Helper()
		res, err := owner.PreviewReschedule(ctx, connect.NewRequest(&ordersv1.PreviewRescheduleRequest{Codes: []string{thursday.GetCode()}, Move: shift(2)}))
		noErr(t, err)
		return res.Msg.GetPerishables()
	}

	got := preview()

	if len(got) != 2 {
		t.Fatalf("perishables = %v, want butter and cream", got)
	}
	b := got[0]
	if b.GetBatchDate() != "2026-10-08" || b.GetNewProductionDate() != "2026-10-10" || b.GetIngredientId() != butter.String() ||
		b.GetIngredientName() != "Butter" || b.GetBaseUnit() != catalogv1.BaseUnit_BASE_UNIT_GRAM || b.GetQuantity() != 200 ||
		b.GetReason() != ordersv1.PerishableReason_PERISHABLE_REASON_EXPIRES || !b.GetStopsAt().AsTime().Equal(wib(9, 10, 0)) {
		t.Errorf("butter = %v, want the 200 g Thursday counts on, expiring Friday 10.00", b)
	}
	c := got[1]
	if c.GetIngredientId() != cream.String() || c.GetIngredientName() != "Krim segar" || c.GetBaseUnit() != catalogv1.BaseUnit_BASE_UNIT_MILLILITRE ||
		c.GetQuantity() != 100 || c.GetReason() != ordersv1.PerishableReason_PERISHABLE_REASON_ORDERED || c.GetStopsAt() != nil {
		t.Errorf("cream = %v, want the 100 ml ordered for Thursday", c)
	}

	var item string
	for _, it := range created.Msg.GetOrder().GetItems() {
		if it.GetIngredientId() == cream.String() {
			item = it.GetId()
		}
	}
	_, err = buying.ReceiveOrder(ctx, connect.NewRequest(&procurementv1.ReceiveOrderRequest{
		OrderId: created.Msg.GetOrder().GetId(), Items: []*procurementv1.ReceivedItem{{ItemId: item, Qty: 1000}},
	}))
	noErr(t, err)
	if got := preview(); len(got) != 2 || got[1].GetReason() != ordersv1.PerishableReason_PERISHABLE_REASON_FRESH_ONLY || got[1].GetQuantity() != 100 {
		t.Errorf("after the cream arrived: %v, want the 100 ml Thursday needs, bought fresh", got)
	}
}
