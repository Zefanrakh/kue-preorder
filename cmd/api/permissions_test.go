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
	// needs is the permission a staffOnly RPC asks for.
	needs identity.Permission
	// roles are the staff roles that may call a staffOnly RPC, written out
	// here instead of asked from the registry, so a change of who may do what
	// shows in this table too.
	roles []identity.Role
	// mfa is whether those roles need a second factor for it (§8).
	mfa bool
	// body is a JSON request that gets past the handler's own parsing, such
	// as of dates, which runs before authorization; "" sends an empty one.
	body string
}

var (
	ownerOnly  = []identity.Role{identity.RoleOwner}
	everyStaff = []identity.Role{identity.RoleOwner, identity.RoleKitchen}
)

func may(module identity.Module, action identity.Action) identity.Permission {
	return identity.Permission{Module: module, Action: action}
}

const (
	oneDay  = `{"date": "2026-10-20"}`
	someDay = `{"from_date": "2026-10-20", "to_date": "2026-10-21"}`
)

// access lists every RPC the API serves. A new RPC belongs here: the tests
// fail until it is.
var access = map[string]rpcAccess{
	catalogv1connect.CatalogAdminServiceListProductsProcedure:              {needs: may(identity.ModuleProducts, identity.ActionRead), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceCreateProductProcedure:             {needs: may(identity.ModuleProducts, identity.ActionCreate), roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceUpdateProductProcedure:             {needs: may(identity.ModuleProducts, identity.ActionUpdate), roles: ownerOnly, mfa: true},
	catalogv1connect.CatalogAdminServiceListVariantsProcedure:              {needs: may(identity.ModuleVariants, identity.ActionRead), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceCreateVariantProcedure:             {needs: may(identity.ModuleVariants, identity.ActionCreate), roles: ownerOnly, mfa: true},
	catalogv1connect.CatalogAdminServiceUpdateVariantProcedure:             {needs: may(identity.ModuleVariants, identity.ActionUpdate), roles: ownerOnly, mfa: true},
	catalogv1connect.CatalogAdminServiceChangeVariantPriceProcedure:        {needs: may(identity.ModuleVariants, identity.ActionChangePrice), roles: ownerOnly, mfa: true},
	catalogv1connect.CatalogAdminServiceListComponentsProcedure:            {needs: may(identity.ModuleComponents, identity.ActionRead), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceCreateComponentProcedure:           {needs: may(identity.ModuleComponents, identity.ActionCreate), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceUpdateComponentProcedure:           {needs: may(identity.ModuleComponents, identity.ActionUpdate), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceListIngredientsProcedure:           {needs: may(identity.ModuleIngredients, identity.ActionRead), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceCreateIngredientProcedure:          {needs: may(identity.ModuleIngredients, identity.ActionCreate), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceUpdateIngredientProcedure:          {needs: may(identity.ModuleIngredients, identity.ActionUpdate), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceListSuppliersProcedure:             {needs: may(identity.ModuleSuppliers, identity.ActionRead), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceCreateSupplierProcedure:            {needs: may(identity.ModuleSuppliers, identity.ActionCreate), roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceUpdateSupplierProcedure:            {needs: may(identity.ModuleSuppliers, identity.ActionUpdate), roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceListPacksProcedure:                 {needs: may(identity.ModulePacks, identity.ActionRead), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceCreatePackProcedure:                {needs: may(identity.ModulePacks, identity.ActionCreate), roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceUpdatePackProcedure:                {needs: may(identity.ModulePacks, identity.ActionUpdate), roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceSetDefaultPackProcedure:            {needs: may(identity.ModulePacks, identity.ActionUpdate), roles: ownerOnly},
	catalogv1connect.CatalogAdminServiceListVariantComponentsProcedure:     {needs: may(identity.ModuleRecipes, identity.ActionRead), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceSetVariantComponentsProcedure:      {needs: may(identity.ModuleRecipes, identity.ActionUpdate), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceListRecipeLinesProcedure:           {needs: may(identity.ModuleRecipes, identity.ActionRead), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceSetRecipeLineProcedure:             {needs: may(identity.ModuleRecipes, identity.ActionUpdate), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceRemoveRecipeLineProcedure:          {needs: may(identity.ModuleRecipes, identity.ActionUpdate), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceFitPreviewProcedure:                {needs: may(identity.ModuleRecipes, identity.ActionRead), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceGetShopProfileSettingsProcedure:    {needs: may(identity.ModuleShopProfile, identity.ActionRead), roles: everyStaff},
	catalogv1connect.CatalogAdminServiceUpdateShopProfileSettingsProcedure: {needs: may(identity.ModuleShopProfile, identity.ActionUpdate), roles: ownerOnly, mfa: true},

	catalogv1connect.StorefrontServiceListShopProductsProcedure: {audience: public},
	catalogv1connect.StorefrontServiceGetShopProductProcedure:   {audience: public},
	catalogv1connect.StorefrontServiceGetShopProfileProcedure:   {audience: public},

	schedulingv1connect.ScheduleAdminServiceGetScheduleSettingsProcedure: {needs: may(identity.ModuleScheduleSettings, identity.ActionRead), roles: everyStaff},
	schedulingv1connect.ScheduleAdminServiceUpdateScheduleSettingsProcedure: {
		needs: may(identity.ModuleScheduleSettings, identity.ActionUpdate), roles: ownerOnly,
		body: `{"pickup_window_start": "09:00", "pickup_window_end": "17:00", "reschedule_answer_hours": 12}`,
	},
	schedulingv1connect.ScheduleAdminServiceListClosedDatesProcedure:  {needs: may(identity.ModuleClosedDates, identity.ActionRead), roles: everyStaff, body: someDay},
	schedulingv1connect.ScheduleAdminServiceAddClosedDateProcedure:    {needs: may(identity.ModuleClosedDates, identity.ActionCreate), roles: everyStaff, body: oneDay},
	schedulingv1connect.ScheduleAdminServiceRemoveClosedDateProcedure: {needs: may(identity.ModuleClosedDates, identity.ActionDelete), roles: everyStaff, body: oneDay},

	schedulingv1connect.ShopScheduleServiceGetShopScheduleProcedure: {audience: public, body: someDay},

	aggregationv1connect.BatchServiceListBatchesProcedure:    {needs: may(identity.ModuleBatches, identity.ActionRead), roles: everyStaff, body: someDay},
	aggregationv1connect.BatchServiceGetBatchProcedure:       {needs: may(identity.ModuleBatches, identity.ActionRead), roles: everyStaff, body: oneDay},
	aggregationv1connect.BatchServiceRecomputeBatchProcedure: {needs: may(identity.ModuleBatches, identity.ActionRecompute), roles: everyStaff, body: oneDay},
	aggregationv1connect.BatchServiceCompleteBatchProcedure:  {needs: may(identity.ModuleBatches, identity.ActionComplete), roles: everyStaff, body: oneDay},

	inventoryv1connect.InventoryServiceListStockProcedure:       {needs: may(identity.ModuleStock, identity.ActionRead), roles: everyStaff},
	inventoryv1connect.InventoryServiceListLotsToCheckProcedure: {needs: may(identity.ModuleStock, identity.ActionRead), roles: everyStaff},
	inventoryv1connect.InventoryServiceReceiveStockProcedure:    {needs: may(identity.ModuleStock, identity.ActionReceive), roles: everyStaff},
	inventoryv1connect.InventoryServiceCheckLotProcedure:        {needs: may(identity.ModuleStock, identity.ActionCheck), roles: everyStaff, body: `{"result": "CHECK_RESULT_OK"}`},
	inventoryv1connect.InventoryServiceCountStockProcedure:      {needs: may(identity.ModuleStock, identity.ActionCount), roles: everyStaff},

	procurementv1connect.ProcurementServiceListOrdersProcedure:   {needs: may(identity.ModulePurchaseOrders, identity.ActionRead), roles: everyStaff, body: oneDay},
	procurementv1connect.ProcurementServiceGetOrderProcedure:     {needs: may(identity.ModulePurchaseOrders, identity.ActionRead), roles: everyStaff},
	procurementv1connect.ProcurementServiceCreateOrderProcedure:  {needs: may(identity.ModulePurchaseOrders, identity.ActionCreate), roles: everyStaff, body: oneDay},
	procurementv1connect.ProcurementServiceReceiveOrderProcedure: {needs: may(identity.ModulePurchaseOrders, identity.ActionReceive), roles: everyStaff},
	procurementv1connect.ProcurementServiceCancelOrderProcedure:  {needs: may(identity.ModulePurchaseOrders, identity.ActionCancel), roles: everyStaff},

	ordersv1connect.OrderAdminServiceListOrdersProcedure:             {needs: may(identity.ModuleOrders, identity.ActionRead), roles: everyStaff, body: someDay},
	ordersv1connect.OrderAdminServiceGetOrderProcedure:               {needs: may(identity.ModuleOrders, identity.ActionRead), roles: everyStaff},
	ordersv1connect.OrderAdminServiceGetPaymentProofUrlProcedure:     {needs: may(identity.ModuleOrders, identity.ActionRead), roles: everyStaff},
	ordersv1connect.OrderAdminServiceAdvanceOrderProcedure:           {needs: may(identity.ModuleOrders, identity.ActionAdvance), roles: everyStaff},
	ordersv1connect.OrderAdminServiceRecordManualPaymentProcedure:    {needs: may(identity.ModuleOrders, identity.ActionRecordPayment), roles: ownerOnly, mfa: true},
	ordersv1connect.OrderAdminServiceCancelOrderProcedure:            {needs: may(identity.ModuleOrders, identity.ActionCancel), roles: ownerOnly, mfa: true},
	ordersv1connect.OrderAdminServicePreviewRescheduleProcedure:      {needs: may(identity.ModuleReschedules, identity.ActionRead), roles: ownerOnly},
	ordersv1connect.OrderAdminServiceRescheduleOrdersProcedure:       {needs: may(identity.ModuleReschedules, identity.ActionCreate), roles: ownerOnly, mfa: true},
	ordersv1connect.OrderAdminServiceGetRescheduleMessagesProcedure:  {needs: may(identity.ModuleReschedules, identity.ActionRead), roles: ownerOnly},
	ordersv1connect.OrderAdminServiceRecordRescheduleAnswerProcedure: {needs: may(identity.ModuleReschedules, identity.ActionRecordAnswer), roles: ownerOnly, mfa: true, body: `{"answer": "RESCHEDULE_ANSWER_ACCEPTED"}`},
	ordersv1connect.OrderAdminServiceListRefundsOwedProcedure:        {needs: may(identity.ModuleRefunds, identity.ActionRead), roles: ownerOnly},
	ordersv1connect.OrderAdminServiceRecordRefundProcedure:           {needs: may(identity.ModuleRefunds, identity.ActionRecord), roles: ownerOnly, mfa: true},

	ordersv1connect.CheckoutServiceQuoteOrderProcedure: {audience: public},
	ordersv1connect.CustomerOrderServicePlaceOrderProcedure: {
		audience: signedIn,
		body:     `{"terms_version": "` + orders.TermsVersion + `", "idempotency_key": "` + uuid.NewString() + `"}`,
	},
	ordersv1connect.CustomerOrderServiceListMyOrdersProcedure:     {audience: signedIn},
	ordersv1connect.CustomerOrderServiceGetMyOrderProcedure:       {audience: signedIn},
	ordersv1connect.CustomerOrderServiceAnswerRescheduleProcedure: {audience: signedIn, body: `{"answer": "RESCHEDULE_ANSWER_ACCEPTED"}`},

	paymentsv1connect.PaymentSettingsServiceGetPaymentSettingsProcedure:  {needs: may(identity.ModulePaymentSettings, identity.ActionRead), roles: everyStaff},
	paymentsv1connect.PaymentSettingsServiceUpdatePaymentPolicyProcedure: {needs: may(identity.ModulePaymentSettings, identity.ActionUpdate), roles: ownerOnly, mfa: true},
	paymentsv1connect.PaymentSettingsServiceUpdatePaymentMethodProcedure: {needs: may(identity.ModulePaymentSettings, identity.ActionUpdate), roles: ownerOnly, mfa: true},
	paymentsv1connect.PaymentSettingsServiceResetPaymentMethodProcedure:  {needs: may(identity.ModulePaymentSettings, identity.ActionUpdate), roles: ownerOnly, mfa: true},

	mediav1connect.MediaServiceUploadImageProcedure: {needs: may(identity.ModulePhotos, identity.ActionCreate), roles: ownerOnly},

	identityv1connect.IdentityServiceWhoAmIProcedure:         {audience: signedIn},
	identityv1connect.StaffServiceListStaffProcedure:         {needs: may(identity.ModuleStaff, identity.ActionRead), roles: ownerOnly, mfa: true},
	identityv1connect.StaffServiceInviteStaffProcedure:       {needs: may(identity.ModuleStaff, identity.ActionInvite), roles: ownerOnly, mfa: true},
	identityv1connect.StaffServiceRevokeStaffInviteProcedure: {needs: may(identity.ModuleStaff, identity.ActionInvite), roles: ownerOnly, mfa: true},
	identityv1connect.StaffServiceSetStaffRoleProcedure:      {needs: may(identity.ModuleStaff, identity.ActionUpdate), roles: ownerOnly, mfa: true},
	identityv1connect.StaffServiceRemoveStaffProcedure:       {needs: may(identity.ModuleStaff, identity.ActionDelete), roles: ownerOnly, mfa: true},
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
		if (a.audience == staffOnly) != (len(a.roles) > 0) || (a.audience == staffOnly) != (a.needs != identity.Permission{}) || (a.mfa && a.audience != staffOnly) {
			t.Errorf("%s: only a staffOnly RPC needs a permission, lists roles or asks for a second factor, and it lists at least one role", procedure)
		}
	}
}

// The registry gives every permission to the roles in access and to nobody
// else, asks for a second factor where access says so and nowhere else, and
// holds no permission that no RPC needs.
func TestAccess_MatchesTheRegistry(t *testing.T) {
	needed := map[identity.Permission]bool{}
	for _, procedure := range slices.Sorted(maps.Keys(access)) {
		a := access[procedure]
		if a.audience != staffOnly {
			continue
		}
		needed[a.needs] = true
		for _, role := range identity.Roles {
			for _, mfa := range []bool{false, true} {
				p := identity.Principal{Roles: []identity.Role{role}, MFA: mfa}
				if got, want := identity.Can(p, a.needs.Module, a.needs.Action), slices.Contains(a.roles, role) && (mfa || !a.mfa); got != want {
					t.Errorf("%s needs %s: Can(%s, second factor %v) = %v, want %v", procedure, a.needs, role, mfa, got, want)
				}
			}
		}
	}
	for _, p := range identity.Permissions() {
		if !needed[p] {
			t.Errorf("no RPC needs %s: take it out of the registry", p)
		}
	}
}
