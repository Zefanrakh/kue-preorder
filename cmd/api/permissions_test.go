package main

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/aggregation/v1/aggregationv1connect"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/catalog/v1/catalogv1connect"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/identity/v1/identityv1connect"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/inventory/v1/inventoryv1connect"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/media/v1/mediav1connect"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/orders/v1/ordersv1connect"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/payments/v1/paymentsv1connect"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/procurement/v1/procurementv1connect"
	"github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/scheduling/v1/schedulingv1connect"
	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/orders"
)

// audience is who an RPC is for.
type audience int

const (
	// staffOnly RPCs are the CMS and the PWA: they need a staff role.
	staffOnly audience = iota
	// public RPCs need no sign-in.
	public
	// signedIn RPCs are for anyone signed in, about themselves: a customer's
	// own orders, who they are, an invite sent to them.
	signedIn
)

// rpcAccess is who may call an RPC (docs/architecture.md §8).
type rpcAccess struct {
	audience audience
	// roles are the staff roles that may call a staffOnly RPC, written out
	// here instead of asked from the code, so a change of who may do what
	// shows in this table.
	roles []identity.Role
	// body is a JSON request that gets past the handler's own parsing, such
	// as of dates, which runs before authorization; "" sends an empty one.
	body string
}

var (
	ownerOnly  = []identity.Role{identity.RoleOwner}
	everyStaff = []identity.Role{identity.RoleOwner, identity.RoleKitchen}
)

const (
	oneDay  = `{"date": "2026-10-20"}`
	someDay = `{"from_date": "2026-10-20", "to_date": "2026-10-21"}`
)

// access lists every RPC the API serves. A new RPC belongs here: the tests
// fail until it is.
var access = map[string]rpcAccess{
	catalogv1connect.CatalogAdminServiceListProductsProcedure:              {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceCreateProductProcedure:             {roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceUpdateProductProcedure:             {roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceListVariantsProcedure:              {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceCreateVariantProcedure:             {roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceUpdateVariantProcedure:             {roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceChangeVariantPriceProcedure:        {roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceListComponentsProcedure:            {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceCreateComponentProcedure:           {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceUpdateComponentProcedure:           {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceListIngredientsProcedure:           {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceCreateIngredientProcedure:          {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceUpdateIngredientProcedure:          {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceListSuppliersProcedure:             {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceCreateSupplierProcedure:            {roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceUpdateSupplierProcedure:            {roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceListPacksProcedure:                 {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceCreatePackProcedure:                {roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceUpdatePackProcedure:                {roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceSetDefaultPackProcedure:            {roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceListVariantComponentsProcedure:     {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceSetVariantComponentsProcedure:      {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceListRecipeLinesProcedure:           {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceSetRecipeLineProcedure:             {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceRemoveRecipeLineProcedure:          {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceFitPreviewProcedure:                {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceGetShopProfileSettingsProcedure:    {roles: everyStaff},
	catalogv1connect.CatalogAdminServiceUpdateShopProfileSettingsProcedure: {roles: ownerOnly},

	catalogv1connect.StorefrontServiceListShopProductsProcedure: {audience: public},
	catalogv1connect.StorefrontServiceGetShopProductProcedure:   {audience: public},
	catalogv1connect.StorefrontServiceGetShopProfileProcedure:   {audience: public},

	schedulingv1connect.ScheduleAdminServiceGetScheduleSettingsProcedure: {roles: everyStaff},
	schedulingv1connect.ScheduleAdminServiceUpdateScheduleSettingsProcedure: {
		roles: ownerOnly,
		body:  `{"pickup_window_start": "09:00", "pickup_window_end": "17:00", "reschedule_answer_hours": 12}`,
	},
	schedulingv1connect.ScheduleAdminServiceListClosedDatesProcedure:  {roles: everyStaff, body: someDay},
	schedulingv1connect.ScheduleAdminServiceAddClosedDateProcedure:    {roles: everyStaff, body: oneDay},
	schedulingv1connect.ScheduleAdminServiceRemoveClosedDateProcedure: {roles: everyStaff, body: oneDay},

	schedulingv1connect.ShopScheduleServiceGetShopScheduleProcedure: {audience: public, body: someDay},

	aggregationv1connect.BatchServiceListBatchesProcedure:    {roles: everyStaff, body: someDay},
	aggregationv1connect.BatchServiceGetBatchProcedure:       {roles: everyStaff, body: oneDay},
	aggregationv1connect.BatchServiceRecomputeBatchProcedure: {roles: everyStaff, body: oneDay},
	aggregationv1connect.BatchServiceCompleteBatchProcedure:  {roles: everyStaff, body: oneDay},

	inventoryv1connect.InventoryServiceListStockProcedure:       {roles: everyStaff},
	inventoryv1connect.InventoryServiceListLotsToCheckProcedure: {roles: everyStaff},
	inventoryv1connect.InventoryServiceReceiveStockProcedure:    {roles: everyStaff},
	inventoryv1connect.InventoryServiceCheckLotProcedure:        {roles: everyStaff, body: `{"result": "CHECK_RESULT_OK"}`},
	inventoryv1connect.InventoryServiceCountStockProcedure:      {roles: everyStaff},

	procurementv1connect.ProcurementServiceListOrdersProcedure:   {roles: everyStaff, body: oneDay},
	procurementv1connect.ProcurementServiceGetOrderProcedure:     {roles: everyStaff},
	procurementv1connect.ProcurementServiceCreateOrderProcedure:  {roles: everyStaff, body: oneDay},
	procurementv1connect.ProcurementServiceReceiveOrderProcedure: {roles: everyStaff},
	procurementv1connect.ProcurementServiceCancelOrderProcedure:  {roles: everyStaff},

	ordersv1connect.OrderAdminServiceListOrdersProcedure:             {roles: everyStaff, body: someDay},
	ordersv1connect.OrderAdminServiceGetOrderProcedure:               {roles: everyStaff},
	ordersv1connect.OrderAdminServiceGetPaymentProofUrlProcedure:     {roles: everyStaff},
	ordersv1connect.OrderAdminServiceAdvanceOrderProcedure:           {roles: everyStaff},
	ordersv1connect.OrderAdminServiceRecordManualPaymentProcedure:    {roles: ownerOnly},
	ordersv1connect.OrderAdminServiceCancelOrderProcedure:            {roles: ownerOnly},
	ordersv1connect.OrderAdminServicePreviewRescheduleProcedure:      {roles: ownerOnly},
	ordersv1connect.OrderAdminServiceRescheduleOrdersProcedure:       {roles: ownerOnly},
	ordersv1connect.OrderAdminServiceGetRescheduleMessagesProcedure:  {roles: ownerOnly},
	ordersv1connect.OrderAdminServiceRecordRescheduleAnswerProcedure: {roles: ownerOnly, body: `{"answer": "RESCHEDULE_ANSWER_ACCEPTED"}`},
	ordersv1connect.OrderAdminServiceListRefundsOwedProcedure:        {roles: ownerOnly},
	ordersv1connect.OrderAdminServiceRecordRefundProcedure:           {roles: ownerOnly},

	ordersv1connect.CheckoutServiceQuoteOrderProcedure: {audience: public},
	ordersv1connect.CustomerOrderServicePlaceOrderProcedure: {
		audience: signedIn,
		body:     `{"terms_version": "` + orders.TermsVersion + `", "idempotency_key": "` + uuid.NewString() + `"}`,
	},
	ordersv1connect.CustomerOrderServiceListMyOrdersProcedure:     {audience: signedIn},
	ordersv1connect.CustomerOrderServiceGetMyOrderProcedure:       {audience: signedIn},
	ordersv1connect.CustomerOrderServiceAnswerRescheduleProcedure: {audience: signedIn, body: `{"answer": "RESCHEDULE_ANSWER_ACCEPTED"}`},

	paymentsv1connect.PaymentSettingsServiceGetPaymentSettingsProcedure:  {roles: everyStaff},
	paymentsv1connect.PaymentSettingsServiceUpdatePaymentPolicyProcedure: {roles: ownerOnly},
	paymentsv1connect.PaymentSettingsServiceUpdatePaymentMethodProcedure: {roles: ownerOnly},
	paymentsv1connect.PaymentSettingsServiceResetPaymentMethodProcedure:  {roles: ownerOnly},

	mediav1connect.MediaServiceUploadImageProcedure: {roles: ownerOnly},

	identityv1connect.IdentityServiceWhoAmIProcedure:         {audience: signedIn},
	identityv1connect.StaffServiceListStaffProcedure:         {roles: ownerOnly},
	identityv1connect.StaffServiceInviteStaffProcedure:       {roles: ownerOnly},
	identityv1connect.StaffServiceRevokeStaffInviteProcedure: {roles: ownerOnly},
	identityv1connect.StaffServiceSetStaffRoleProcedure:      {roles: ownerOnly},
	identityv1connect.StaffServiceRemoveStaffProcedure:       {roles: ownerOnly},
	identityv1connect.StaffServiceAcceptStaffInviteProcedure: {audience: signedIn},
}

// servedRPCs are the procedures of every service in the generated
// descriptors linked into this binary. A service can only be served from its
// generated package, so none is missing here.
func servedRPCs() []string {
	var out []string
	protoregistry.GlobalFiles.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		if !strings.HasPrefix(string(f.Package()), "kuepreorder.") {
			return true
		}
		for i := range f.Services().Len() {
			s := f.Services().Get(i)
			for j := range s.Methods().Len() {
				out = append(out, "/"+string(s.FullName())+"/"+string(s.Methods().Get(j).Name()))
			}
		}
		return true
	})
	slices.Sort(out)
	return out
}

func TestAccess_ListsEveryRPC(t *testing.T) {
	served := servedRPCs()
	if len(served) < 80 {
		t.Fatalf("found %d RPCs in the generated descriptors, want at least the 80 of 2026-12", len(served))
	}
	for _, procedure := range served {
		if _, ok := access[procedure]; !ok {
			t.Errorf("%s is not in access: say who may call it", procedure)
		}
	}
	for _, procedure := range slices.Sorted(maps.Keys(access)) {
		a := access[procedure]
		if !slices.Contains(served, procedure) {
			t.Errorf("%s is in access but not in the generated descriptors", procedure)
		}
		if (a.audience == staffOnly) != (len(a.roles) > 0) {
			t.Errorf("%s: only a staffOnly RPC lists roles, and it lists at least one", procedure)
		}
	}
}
