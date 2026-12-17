//go:build integration

package main

import (
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	catalogv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/catalog/v1"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/catalog/v1/catalogv1connect"
	inventoryv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/inventory/v1"
	ordersv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/orders/v1"
	paymentsv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/payments/v1"
	procurementv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/procurement/v1"
	schedulingv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/scheduling/v1"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/scheduling/v1/schedulingv1connect"
)

// Postgres text cannot hold NUL: every module saves the text without it,
// where it used to answer Internal (#64).
func TestAPI_NULInTextIsDropped(t *testing.T) {
	w := newWired(t)
	ctx := t.Context()
	_, flour := w.withRecipe(t)
	ownerOrders, owner := w.staff(t, "owner")
	auth := w.bearer(t, owner, "")
	saved := func(name, want, query string, args ...any) {
		t.Helper()
		var got string
		if err := w.d.Pool().QueryRow(ctx, query, args...).Scan(&got); err != nil || got != want {
			t.Errorf("%s: saved %q, %v; want %q", name, got, err, want)
		}
	}

	cms := catalogv1connect.NewCatalogAdminServiceClient(w.http, w.url, auth)
	product, err := cms.CreateProduct(ctx, connect.NewRequest(&catalogv1.CreateProductRequest{Name: "Roti\x00", Slug: "roti", Description: "Lem\x00but"}))
	noErr(t, err)
	if p := product.Msg.GetProduct(); p.GetName() != "Roti" || p.GetDescription() != "Lembut" {
		t.Errorf("product = %v", p)
	}
	variant, err := cms.CreateVariant(ctx, connect.NewRequest(&catalogv1.CreateVariantRequest{
		ProductId: product.Msg.GetProduct().GetId(), Sku: "R\x001", Name: "Besar", Options: map[string]string{"ra\x00sa": "ke\x00ju"},
		PriceIdr: 9000, ProductionMinutes: 60, MinNoticeHours: 12,
	}))
	noErr(t, err)
	if v := variant.Msg.GetVariant(); v.GetSku() != "R1" || v.GetOptions()["rasa"] != "keju" || len(v.GetOptions()) != 1 {
		t.Errorf("variant = %v", v)
	}

	schedules := schedulingv1connect.NewScheduleAdminServiceClient(w.http, w.url, auth)
	_, err = schedules.AddClosedDate(ctx, connect.NewRequest(&schedulingv1.AddClosedDateRequest{Date: "2026-10-20", Reason: "Pu\x00lang kampung"}))
	noErr(t, err)
	saved("closed date", "Pulang kampung", "select reason from closed_dates where date = '2026-10-20'")

	order := w.placeRequest(8, uuid.NewString())
	order.CustomerName, order.Notes = "Sa\x00ri", "Tanpa\x00 kacang"
	placed, err := w.customer(t, "6281234567890").PlaceOrder(ctx, connect.NewRequest(order))
	noErr(t, err)
	if o := placed.Msg.GetOrder(); o.GetNotes() != "Tanpa kacang" {
		t.Errorf("order notes = %q", o.GetNotes())
	}
	saved("customer", "Sari", "select name from customers")
	_, err = ownerOrders.RecordManualPayment(ctx, connect.NewRequest(&ordersv1.RecordManualPaymentRequest{
		Code: placed.Msg.GetOrder().GetCode(), AmountIdr: 80000, Reference: "BCA\x00 1", Note: "D\x00P",
	}))
	noErr(t, err)
	saved("manual payment", "BCA 1", "select raw->>'reference' from payments where provider = 'manual'")

	settings := w.settings(t, "owner")
	current, err := settings.GetPaymentSettings(ctx, connect.NewRequest(&paymentsv1.GetPaymentSettingsRequest{}))
	noErr(t, err)
	policy := current.Msg.GetSettings().GetPolicy()
	policy.DpMinTotalIdr = 200000
	_, err = settings.UpdatePaymentPolicy(ctx, connect.NewRequest(&paymentsv1.UpdatePaymentPolicyRequest{Policy: policy, Reason: "Pesanan\x00 besar"}))
	noErr(t, err)
	saved("payment policy", "Pesanan besar", "select reason from audit_log where action like 'payments.%' and reason like 'Pesanan%'")

	lot, err := w.inventory(t, "kitchen").ReceiveStock(ctx, connect.NewRequest(&inventoryv1.ReceiveStockRequest{
		IdempotencyKey: uuid.NewString(), IngredientId: flour.String(), Qty: 100, Note: "Toko\x00 Sinar",
	}))
	noErr(t, err)
	if l := lot.Msg.GetLot(); l.GetNote() != "Toko Sinar" {
		t.Errorf("lot note = %q", l.GetNote())
	}

	bought, err := w.procurement(t, "kitchen").CreateOrder(ctx, connect.NewRequest(&procurementv1.CreateOrderRequest{
		Date: "2026-10-08", SupplierId: w.flourLine(t).GetPack().GetSupplierId(), Note: "Antar\x00 pagi",
	}))
	noErr(t, err)
	if o := bought.Msg.GetOrder(); o.GetNote() != "Antar pagi" {
		t.Errorf("procurement note = %q", o.GetNote())
	}
}
