//go:build integration

package postgres_test

import (
	"bytes"
	"testing"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/identity/postgres"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

// The database is the last guard on staff: the service checks all of this
// first.
func TestStaffSchema_Constraints(t *testing.T) {
	d := dbtest.New(t)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	hash := bytes.Repeat([]byte{1}, 32)
	insertInvite := func(email, role string, tokenHash []byte, extra string) error {
		_, err := d.Pool().Exec(ctx, `
			insert into staff_invites (tenant_id, email, role, token_hash, invited_by, created_at, expires_at`+extra,
			tenant, email, role, tokenHash, uuid.New(), createdAt)
		return err
	}
	const values = `) values ($1, $2, $3, $4, $5, $6::timestamptz, $6::timestamptz + interval '7 days'`

	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"member email in capitals", func() error {
			_, err := d.Pool().Exec(ctx, "insert into staff_members (tenant_id, auth_user_id, email, created_at) values ($1, $2, 'Ibu@contoh.com', $3)", tenant, uuid.New(), createdAt)
			return err
		}(), "23514"},
		{"a role without a member", func() error {
			_, err := d.Pool().Exec(ctx, "insert into staff_roles (tenant_id, auth_user_id, role, created_at) values ($1, $2, 'owner', $3)", tenant, uuid.New(), createdAt)
			return err
		}(), "23503"}, // foreign_key_violation
		{"invite without an email", insertInvite("", "kitchen", hash, values+")"), "23514"},
		{"invite email in capitals", insertInvite("Ibu@contoh.com", "kitchen", hash, values+")"), "23514"},
		{"invite for an unknown role", insertInvite("ibu@contoh.com", "admin", hash, values+")"), "23514"},
		{"invite token hash too short", insertInvite("ibu@contoh.com", "kitchen", hash[:31], values+")"), "23514"},
		{"invite expiring when made", insertInvite("ibu@contoh.com", "kitchen", hash, ") values ($1, $2, $3, $4, $5, $6, $6)"), "23514"},
		{"accepted without a time", insertInvite("ibu@contoh.com", "kitchen", hash, ", accepted_by"+values+", $5)"), "23514"},
		{"accepted and revoked", insertInvite("ibu@contoh.com", "kitchen", hash, ", accepted_by, accepted_at, revoked_at"+values+", $5, $6, $6)"), "23514"},
	} {
		if code := pgCode(tt.err); code != tt.want {
			t.Errorf("%s: error = %v (code %q), want %s", tt.name, tt.err, code, tt.want)
		}
	}

	// One open invite per email: a revoked or accepted one does not count.
	if err := insertInvite("ibu@contoh.com", "kitchen", hash, values+")"); err != nil {
		t.Fatalf("first open invite: %v", err)
	}
	if code := pgCode(insertInvite("ibu@contoh.com", "owner", bytes.Repeat([]byte{2}, 32), values+")")); code != "23505" {
		t.Errorf("second open invite for the email: code %q, want unique_violation", code)
	}
	if err := insertInvite("ibu@contoh.com", "owner", bytes.Repeat([]byte{3}, 32), ", revoked_at"+values+", $6)"); err != nil {
		t.Errorf("a revoked invite beside the open one: %v", err)
	}
	if code := pgCode(insertInvite("lain@contoh.com", "owner", hash, values+")")); code != "23505" {
		t.Errorf("a token hash used twice: code %q, want unique_violation", code)
	}
}

// Removing a member removes their roles: no role outlives its member.
func TestRemoveStaffMember_TakesTheRoles(t *testing.T) {
	d := dbtest.New(t)
	q := postgres.New(d.Pool())
	tenant, user := dbtest.DefaultTenantID, uuid.New()
	member(t, q, tenant, user)
	for _, role := range []string{"owner", "kitchen"} {
		if err := q.GrantStaffRole(t.Context(), postgres.GrantStaffRoleParams{TenantID: tenant, AuthUserID: user, Role: role, CreatedAt: createdAt}); err != nil {
			t.Fatalf("GrantStaffRole(%s) error = %v", role, err)
		}
	}

	n, err := q.RemoveStaffMember(t.Context(), postgres.RemoveStaffMemberParams{TenantID: tenant, AuthUserID: user})
	if err != nil || n != 1 {
		t.Fatalf("RemoveStaffMember() = %d, %v; want 1 row", n, err)
	}
	roles, err := q.ListStaffRoles(t.Context(), postgres.ListStaffRolesParams{TenantID: tenant, AuthUserID: user})
	if err != nil || len(roles) != 0 {
		t.Errorf("roles after removing the member = %v, %v; want none", roles, err)
	}
}
