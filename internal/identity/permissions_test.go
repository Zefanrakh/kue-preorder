package identity_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
)

// Which role holds which permission is tested per RPC in
// cmd/api/permissions_test.go; here are the rules of the registry itself.

// holding is someone with roles who signed in with a second factor.
func holding(roles ...identity.Role) identity.Principal {
	p := withPassword(roles...)
	p.MFA = true
	return p
}

// withPassword is someone with roles who signed in with a password alone.
func withPassword(roles ...identity.Role) identity.Principal {
	return identity.Principal{AuthUserID: uuid.New(), TenantID: uuid.New(), Roles: roles}
}

func TestCan(t *testing.T) {
	tests := []struct {
		name   string
		who    identity.Principal
		module identity.Module
		action identity.Action
		want   bool
	}{
		{"owner cancels an order", holding(identity.RoleOwner), identity.ModuleOrders, identity.ActionCancel, true},
		{"kitchen may not", holding(identity.RoleKitchen), identity.ModuleOrders, identity.ActionCancel, false},
		{"kitchen reads orders", holding(identity.RoleKitchen), identity.ModuleOrders, identity.ActionRead, true},
		{"one of two roles is enough", holding(identity.RoleKitchen, identity.RoleOwner), identity.ModuleOrders, identity.ActionCancel, true},
		{"owner on a password alone cancels", withPassword(identity.RoleOwner), identity.ModuleOrders, identity.ActionCancel, false},
		{"owner on a password alone reads orders", withPassword(identity.RoleOwner), identity.ModuleOrders, identity.ActionRead, true},
		{"no role", holding(), identity.ModuleOrders, identity.ActionRead, false},
		{"nobody", identity.Principal{}, identity.ModuleOrders, identity.ActionRead, false},
		{"unknown role", holding("admin"), identity.ModuleOrders, identity.ActionRead, false},
		{"action the module does not have, owner", holding(identity.RoleOwner), identity.ModuleProducts, identity.ActionPublish, false},
		{"another module's action, owner", holding(identity.RoleOwner), identity.ModuleProducts, identity.ActionCancel, false},
		{"unknown module, owner", holding(identity.RoleOwner), "vouchers", identity.ActionRead, false},
		{"nothing named, owner", holding(identity.RoleOwner), "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := identity.Can(tt.who, tt.module, tt.action); got != tt.want {
				t.Errorf("Can(%v, %s, %s) = %v, want %v", tt.who.Roles, tt.module, tt.action, got, tt.want)
			}
		})
	}
}

// Every permission has a holder, the owner holds them all, and whoever may
// do something in a module may read it. Photos alone have nothing to read.
func TestPermissions_Rules(t *testing.T) {
	permissions := identity.Permissions()
	if len(permissions) == 0 {
		t.Fatal("no permissions")
	}
	for _, p := range permissions {
		if p.Module == "" || p.Action == "" || strings.ToLower(p.String()) != p.String() {
			t.Errorf("%q is not a lowercase module.action", p)
		}
		if !identity.Can(holding(identity.RoleOwner), p.Module, p.Action) {
			t.Errorf("the owner may not %s", p)
		}
		// ibu's PWA stays a password away: nothing of the kitchen's asks for more.
		if k := identity.RoleKitchen; identity.Can(holding(k), p.Module, p.Action) != identity.Can(withPassword(k), p.Module, p.Action) {
			t.Errorf("the kitchen needs a second factor to %s", p)
		}
		for _, role := range identity.Roles {
			who := holding(role)
			if p.Module != identity.ModulePhotos && identity.Can(who, p.Module, p.Action) && !identity.Can(who, p.Module, identity.ActionRead) {
				t.Errorf("%s may %s but not read %s", role, p, p.Module)
			}
		}
	}
}

type caller struct {
	p   identity.Principal
	err error
}

func (c caller) Principal(context.Context) (identity.Principal, error) { return c.p, c.err }

func TestAuthorize(t *testing.T) {
	owner, down := holding(identity.RoleOwner), errors.New("database down")

	p, err := identity.Authorize(t.Context(), caller{p: owner}, identity.ModuleStaff, identity.ActionRead)
	if err != nil || p.AuthUserID != owner.AuthUserID || p.TenantID != owner.TenantID {
		t.Errorf("owner: %v, %v, want the owner", p, err)
	}
	tests := []struct {
		name string
		who  caller
		want error
		mfa  bool // told to bring a second factor
	}{
		{"not signed in", caller{err: identity.ErrUnauthenticated}, identity.ErrUnauthenticated, false},
		{"role lookup failing", caller{err: down}, down, false},
		{"owner on a password alone", caller{p: withPassword(identity.RoleOwner)}, identity.ErrForbidden, true},
		{"kitchen", caller{p: holding(identity.RoleKitchen)}, identity.ErrForbidden, false},
		{"kitchen on a password alone", caller{p: withPassword(identity.RoleKitchen)}, identity.ErrForbidden, false},
		{"customer", caller{p: withPassword()}, identity.ErrForbidden, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := identity.Authorize(t.Context(), tt.who, identity.ModuleStaff, identity.ActionRead)
			if !errors.Is(err, tt.want) || p.TenantID != uuid.Nil {
				t.Errorf("Authorize() = %v, %v, want no principal and %v", p, err, tt.want)
			}
			if got := errors.Is(err, identity.ErrMFARequired); got != tt.mfa {
				t.Errorf("asked for a second factor: %v, want %v", got, tt.mfa)
			}
			if errors.Is(tt.want, identity.ErrForbidden) && !strings.HasSuffix(err.Error(), "needs staff.read") {
				t.Errorf("error = %q, want the permission named", err)
			}
		})
	}
}
