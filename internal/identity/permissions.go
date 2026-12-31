package identity

import (
	"cmp"
	"context"
	"fmt"
	"slices"
)

// Module is a part of the shop's admin, the CMS and the PWA, whose access is
// decided as one: a kind of record, or one topic of settings.
type Module string

// The admin modules.
const (
	ModuleProducts         Module = "products"
	ModuleVariants         Module = "variants"
	ModuleComponents       Module = "components"
	ModuleIngredients      Module = "ingredients"
	ModuleRecipes          Module = "recipes" // a variant's components and a component's ingredients
	ModuleSuppliers        Module = "suppliers"
	ModulePacks            Module = "packs"
	ModulePhotos           Module = "photos" // product photos and payment proofs (§9.10)
	ModuleShopProfile      Module = "shop_profile"
	ModuleScheduleSettings Module = "schedule_settings"
	ModuleClosedDates      Module = "closed_dates"
	ModulePaymentSettings  Module = "payment_settings"
	ModuleBatches          Module = "batches"
	ModuleStock            Module = "stock"
	ModulePurchaseOrders   Module = "purchase_orders"
	ModuleOrders           Module = "orders"
	ModuleReschedules      Module = "reschedules" // moving orders to another day (§16)
	ModuleRefunds          Module = "refunds"
	ModuleStaff            Module = "staff"
)

// Action is something staff do in a module.
type Action string

// The actions most modules share. No module has ActionPublish yet: showing
// something in the shop is part of updating it (ADR 0006).
const (
	ActionRead    Action = "read"
	ActionCreate  Action = "create"
	ActionUpdate  Action = "update"
	ActionDelete  Action = "delete"
	ActionPublish Action = "publish"
)

// Actions of the business that none of the shared ones describe.
const (
	ActionChangePrice   Action = "change_price"
	ActionRecompute     Action = "recompute"
	ActionComplete      Action = "complete"
	ActionReceive       Action = "receive"
	ActionCheck         Action = "check"
	ActionCount         Action = "count"
	ActionCancel        Action = "cancel"
	ActionAdvance       Action = "advance"
	ActionRecordPayment Action = "record_payment"
	ActionRecordAnswer  Action = "record_answer"
	ActionRecord        Action = "record"
	ActionInvite        Action = "invite"
)

// grant is who holds a permission and how they must have signed in for it.
type grant struct {
	roles []Role
	mfa   bool // only in a session that passed a second factor
}

// The grants there are. everyStaff names its roles rather than taking Roles,
// so a new role starts with nothing. ownerWithMFA is for money, for who is
// staff, for what is on sale, and for what customers read about reaching the
// shop: the owner's password alone must not be enough to change any of them
// (ADR 0007 to 0009). The kitchen never needs a second factor.
var (
	ownerOnly    = grant{roles: []Role{RoleOwner}}
	ownerWithMFA = grant{roles: []Role{RoleOwner}, mfa: true}
	everyStaff   = grant{roles: []Role{RoleOwner, RoleKitchen}}
)

// registry is the one place that says who may do what in the admin (§8):
// every module, its actions, and the grant of each. What is not here is
// refused, also for the owner. Whoever holds an action in a module can
// also read it; only ModulePhotos has nothing to read, because a photo is
// seen through the product or the order it belongs to.
var registry = map[Module]map[Action]grant{
	// Updating a product or a variant can lower a price without changing one:
	// a cheap one takes a dear one's name, or an old one goes back on sale. A
	// new product alone is not on sale; it needs a variant, which comes with a
	// price and so asks for as much as changing one.
	ModuleProducts:    {ActionRead: everyStaff, ActionCreate: ownerOnly, ActionUpdate: ownerWithMFA},
	ModuleVariants:    {ActionRead: everyStaff, ActionCreate: ownerWithMFA, ActionUpdate: ownerWithMFA, ActionChangePrice: ownerWithMFA},
	ModuleComponents:  {ActionRead: everyStaff, ActionCreate: everyStaff, ActionUpdate: everyStaff},
	ModuleIngredients: {ActionRead: everyStaff, ActionCreate: everyStaff, ActionUpdate: everyStaff},
	// Taking an ingredient out of a recipe updates the recipe.
	ModuleRecipes:   {ActionRead: everyStaff, ActionUpdate: everyStaff},
	ModuleSuppliers: {ActionRead: everyStaff, ActionCreate: ownerOnly, ActionUpdate: ownerOnly},
	ModulePacks:     {ActionRead: everyStaff, ActionCreate: ownerOnly, ActionUpdate: ownerOnly},
	ModulePhotos:    {ActionCreate: ownerOnly},
	// The profile holds the WhatsApp number customers write to about paying.
	ModuleShopProfile: {ActionRead: everyStaff, ActionUpdate: ownerWithMFA},

	ModuleScheduleSettings: {ActionRead: everyStaff, ActionUpdate: ownerOnly},
	// The kitchen closes days too: ibu knows best when she cannot bake.
	ModuleClosedDates:     {ActionRead: everyStaff, ActionCreate: everyStaff, ActionDelete: everyStaff},
	ModulePaymentSettings: {ActionRead: everyStaff, ActionUpdate: ownerWithMFA},

	ModuleBatches:        {ActionRead: everyStaff, ActionRecompute: everyStaff, ActionComplete: everyStaff},
	ModuleStock:          {ActionRead: everyStaff, ActionReceive: everyStaff, ActionCheck: everyStaff, ActionCount: everyStaff},
	ModulePurchaseOrders: {ActionRead: everyStaff, ActionCreate: everyStaff, ActionReceive: everyStaff, ActionCancel: everyStaff},

	// The kitchen moves orders through production; money is the owner's.
	ModuleOrders: {ActionRead: everyStaff, ActionAdvance: everyStaff, ActionRecordPayment: ownerWithMFA, ActionCancel: ownerWithMFA},
	// Moving orders sends the owner's own words to customers, who may then
	// cancel for all their money back. Recording that one declined does cancel,
	// so it asks for as much as orders.cancel.
	ModuleReschedules: {ActionRead: ownerOnly, ActionCreate: ownerWithMFA, ActionRecordAnswer: ownerWithMFA},
	ModuleRefunds:     {ActionRead: ownerOnly, ActionRecord: ownerWithMFA},

	// Invite and update hand out any role, owner included, also to oneself:
	// whoever holds one of them can become the owner.
	ModuleStaff: {ActionRead: ownerWithMFA, ActionInvite: ownerWithMFA, ActionUpdate: ownerWithMFA, ActionDelete: ownerWithMFA},
}

// Permission is one action in one module.
type Permission struct {
	Module Module
	Action Action
}

// String returns the permission as "module.action", such as "orders.cancel".
func (p Permission) String() string { return string(p.Module) + "." + string(p.Action) }

// Permissions lists every permission there is, by module and action.
func Permissions() []Permission {
	var out []Permission
	for m, actions := range registry {
		for a := range actions {
			out = append(out, Permission{Module: m, Action: a})
		}
	}
	slices.SortFunc(out, func(a, b Permission) int {
		return cmp.Or(cmp.Compare(a.Module, b.Module), cmp.Compare(a.Action, b.Action))
	})
	return out
}

// Can reports whether p may do action in module, signed in as they are now.
// It is the only question that decides access to the admin: services, the
// HTTP guard of uploads, and the screens ask it instead of looking at roles.
func Can(p Principal, module Module, action Action) bool {
	return refusal(p, module, action) == nil
}

// refusal says why p may not do action in module, naming the permission; nil
// when they may. ErrMFARequired is only for someone whose role allows it, so
// nobody else is told to bring a second factor.
func refusal(p Principal, module Module, action Action) error {
	holds := func(r Role) bool { return roleHolds(r, module, action) }
	var why error
	switch {
	case !slices.ContainsFunc(p.Roles, holds):
		why = ErrForbidden
	case registry[module][action].mfa && !p.MFA:
		why = ErrMFARequired
	default:
		return nil
	}
	return fmt.Errorf("%w: needs %s", why, Permission{Module: module, Action: action})
}

// roleHolds reports whether role holds the permission, however its holder
// signs in. It is about what a role is worth, not about a caller: that is Can.
func roleHolds(role Role, module Module, action Action) bool {
	return slices.Contains(registry[module][action].roles, role)
}

// Principals tells who is calling; *Service implements it.
type Principals interface {
	Principal(ctx context.Context) (Principal, error)
}

// Authorize returns the caller when they may do action in module. It returns
// ErrUnauthenticated without a signed-in user, ErrMFARequired when their role
// allows it but only with a second factor, and ErrForbidden otherwise. Both
// refusals name the permission, and errors.Is finds ErrForbidden in both.
func Authorize(ctx context.Context, principals Principals, module Module, action Action) (Principal, error) {
	p, err := principals.Principal(ctx)
	if err != nil {
		return Principal{}, err
	}
	if err := refusal(p, module, action); err != nil {
		return Principal{}, err
	}
	return p, nil
}
