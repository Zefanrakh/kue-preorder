package connect

import (
	"testing"

	identityv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/identity/v1"
	"github.com/Zefanrakh/kue-preorder/internal/identity"
)

// A role the server does not know, from a newer client or a typo, is no role:
// the service then refuses it with a field error instead of guessing.
func TestRoleFromProto(t *testing.T) {
	for in, want := range map[identityv1.StaffRole]identity.Role{
		identityv1.StaffRole_STAFF_ROLE_OWNER:       identity.RoleOwner,
		identityv1.StaffRole_STAFF_ROLE_KITCHEN:     identity.RoleKitchen,
		identityv1.StaffRole_STAFF_ROLE_UNSPECIFIED: "",
		identityv1.StaffRole(99):                    "",
	} {
		if got := roleFromProto(in); got != want {
			t.Errorf("roleFromProto(%v) = %q, want %q", in, got, want)
		}
	}
}
