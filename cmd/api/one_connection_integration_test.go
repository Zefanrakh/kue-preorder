//go:build integration

package main

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	aggregationv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/aggregation/v1"
	catalogv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/catalog/v1"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/catalog/v1/catalogv1connect"
	identityv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/identity/v1"
	inventoryv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/inventory/v1"
	mediav1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/media/v1"
	ordersv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/orders/v1"
	paymentsv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/payments/v1"
	procurementv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/procurement/v1"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

// A unit of work runs on the one connection its transaction holds (#80):
// with a pool of one, anything that takes a second waits for itself. The main
// steps of an order's day go through, each within seconds;
// internal/archtest covers the repositories no step reaches.
func TestAPI_OneConnectionIsEnough(t *testing.T) {
	w := newWiredOn(t, dbtest.NewOneConnection(t))
	// The setup and the helpers have no deadline of their own.
	stuck := time.AfterFunc(2*time.Minute, func() { panic("a step outside the deadlines waits for a second connection") })
	defer stuck.Stop()
	step := func(name string, do func(ctx context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := do(ctx); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	_, flour := w.withRecipe(t)
	orders, owner := w.staff(t, "owner")
	kitchen := w.inventory(t, "kitchen")
	batches := w.batches(t, "kitchen")
	buying := w.procurement(t, "kitchen")
	cms := catalogv1connect.NewCatalogAdminServiceClient(w.http, w.url, w.bearer(t, owner, ""))
	settings := w.settings(t, "owner")
	staff := w.staffClient(t, owner, "owner@contoh.com")

	var code string
	step("place an order", func(ctx context.Context) error {
		res, err := w.customer(t, "6281234567890").PlaceOrder(ctx, connect.NewRequest(w.placeRequest(8, uuid.NewString())))
		if err == nil {
			code = res.Msg.GetOrder().GetCode()
		}
		return err
	})
	photos := w.media(t, owner)
	var proof string
	step("upload a proof", func(ctx context.Context) error {
		res, err := photos.UploadImage(ctx, connect.NewRequest(&mediav1.UploadImageRequest{Purpose: mediav1.ImagePurpose_IMAGE_PURPOSE_PAYMENT_PROOF, Content: jpeg(1000)}))
		if err == nil {
			proof = res.Msg.GetPath()
		}
		return err
	})
	step("record the whole payment, with its proof", func(ctx context.Context) error {
		_, err := orders.RecordManualPayment(ctx, connect.NewRequest(&ordersv1.RecordManualPaymentRequest{Code: code, AmountIdr: 160000, Reference: "BCA 1", Note: "Lunas", ProofPath: proof}))
		return err
	})
	step("show a product photo", func(ctx context.Context) error {
		res, err := photos.UploadImage(ctx, connect.NewRequest(&mediav1.UploadImageRequest{Purpose: mediav1.ImagePurpose_IMAGE_PURPOSE_PRODUCT_PHOTO, Content: jpeg(1000)}))
		if err != nil {
			return err
		}
		_, err = cms.CreateProduct(ctx, connect.NewRequest(&catalogv1.CreateProductRequest{Name: "Bolu", Slug: "bolu", ImagePath: res.Msg.GetPath()}))
		return err
	})
	step("move another order", func(ctx context.Context) error {
		res, err := w.customer(t, "6285700001111").PlaceOrder(ctx, connect.NewRequest(w.placeRequest(9, uuid.NewString())))
		if err != nil {
			return err
		}
		o := res.Msg.GetOrder()
		_, err = orders.RescheduleOrders(ctx, connect.NewRequest(&ordersv1.RescheduleOrdersRequest{
			IdempotencyKey: uuid.NewString(), Move: shift(1), Reason: ordersv1.RescheduleReason_RESCHEDULE_REASON_SHOP_CLOSED,
			Orders: []*ordersv1.RescheduleItem{{Code: o.GetCode(), PickupAt: o.GetSchedule().GetPickupAt()}},
		}))
		if err != nil {
			return err
		}
		_, err = orders.RecordRescheduleAnswer(ctx, connect.NewRequest(&ordersv1.RecordRescheduleAnswerRequest{
			Code: o.GetCode(), Answer: ordersv1.RescheduleAnswer_RESCHEDULE_ANSWER_DECLINED, Note: "Lewat WhatsApp",
			NewPickupAt: timestamppb.New(o.GetSchedule().GetPickupAt().AsTime().AddDate(0, 0, 1)),
		}))
		return err
	})
	step("compute the batch", func(ctx context.Context) error {
		_, err := batches.RecomputeBatch(ctx, connect.NewRequest(&aggregationv1.RecomputeBatchRequest{Date: "2026-10-08"}))
		return err
	})
	step("receive stock", func(ctx context.Context) error {
		_, err := kitchen.ReceiveStock(ctx, connect.NewRequest(&inventoryv1.ReceiveStockRequest{IdempotencyKey: uuid.NewString(), IngredientId: flour.String(), Qty: 200}))
		return err
	})
	step("count stock", func(ctx context.Context) error {
		_, err := kitchen.CountStock(ctx, connect.NewRequest(&inventoryv1.CountStockRequest{IdempotencyKey: uuid.NewString(), IngredientId: flour.String(), ActualQty: 150, Reason: "Tumpah"}))
		return err
	})
	var bought *procurementv1.PurchaseOrder
	supplier := w.flourLine(t).GetPack().GetSupplierId()
	step("order from the supplier", func(ctx context.Context) error {
		res, err := buying.CreateOrder(ctx, connect.NewRequest(&procurementv1.CreateOrderRequest{Date: "2026-10-08", SupplierId: supplier}))
		if err == nil {
			bought = res.Msg.GetOrder()
		}
		return err
	})
	step("receive from the supplier", func(ctx context.Context) error {
		_, err := buying.ReceiveOrder(ctx, connect.NewRequest(&procurementv1.ReceiveOrderRequest{
			OrderId: bought.GetId(), Items: []*procurementv1.ReceivedItem{{ItemId: bought.GetItems()[0].GetId(), Qty: 1000}},
		}))
		return err
	})
	step("preview a move", func(ctx context.Context) error {
		_, err := orders.PreviewReschedule(ctx, connect.NewRequest(&ordersv1.PreviewRescheduleRequest{Codes: []string{code}, Move: shift(1)}))
		return err
	})
	step("change a price", func(ctx context.Context) error {
		_, err := cms.ChangeVariantPrice(ctx, connect.NewRequest(&catalogv1.ChangeVariantPriceRequest{Id: w.donut.ID.String(), PriceIdr: 9000, Reason: "Bahan naik"}))
		return err
	})
	step("change the payment policy", func(ctx context.Context) error {
		got, err := settings.GetPaymentSettings(ctx, connect.NewRequest(&paymentsv1.GetPaymentSettingsRequest{}))
		if err != nil {
			return err
		}
		policy := got.Msg.GetSettings().GetPolicy()
		policy.DpMinTotalIdr = 200000
		_, err = settings.UpdatePaymentPolicy(ctx, connect.NewRequest(&paymentsv1.UpdatePaymentPolicyRequest{Policy: policy, Reason: "Pesanan besar"}))
		return err
	})
	step("invite staff", func(ctx context.Context) error {
		_, err := staff.InviteStaff(ctx, connect.NewRequest(&identityv1.InviteStaffRequest{Email: "ibu@contoh.com", Role: identityv1.StaffRole_STAFF_ROLE_KITCHEN}))
		return err
	})
	step("bake and hand over", func(ctx context.Context) error {
		for _, to := range []ordersv1.OrderStatus{ordersv1.OrderStatus_ORDER_STATUS_IN_PRODUCTION, ordersv1.OrderStatus_ORDER_STATUS_READY, ordersv1.OrderStatus_ORDER_STATUS_COMPLETED} {
			if _, err := orders.AdvanceOrder(ctx, connect.NewRequest(&ordersv1.AdvanceOrderRequest{Code: code, Status: to})); err != nil {
				return err
			}
		}
		return nil
	})
	step("finish the batch", func(ctx context.Context) error {
		w.clock.Set(wib(8, 12, 0))
		_, err := w.batches(t, "kitchen").CompleteBatch(ctx, connect.NewRequest(&aggregationv1.CompleteBatchRequest{Date: "2026-10-08"}))
		return err
	})
}
