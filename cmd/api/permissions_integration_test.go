//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/identity/identitytest"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

// call sends body to procedure as JSON and returns the Connect code it is
// answered with, "ok" for a success.
func (w *wired) call(t *testing.T, procedure, token, body string) string {
	t.Helper()
	if body == "" {
		body = "{}"
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, w.url+procedure, strings.NewReader(body))
	noErr(t, err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := w.http.Do(req)
	noErr(t, err)
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	noErr(t, err)
	if res.StatusCode == http.StatusOK {
		return "ok"
	}
	var answer struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil || answer.Code == "" {
		t.Fatalf("%s: HTTP %d without a Connect error: is it served? %s", procedure, res.StatusCode, raw)
	}
	return answer.Code
}

// denials are the permissions refused so far, as the log names them.
func (w *wired) denials(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, rec := range w.logs.records(t) {
		if rec["msg"] == "permission denied" {
			_, permission, _ := strings.Cut(fmt.Sprint(rec["error"]), "needs ")
			out = append(out, permission)
		}
	}
	return out
}

// TestAccess_EveryRPC calls every RPC over HTTP as nobody, as a signed-in
// customer without a role, and as each staff role, and compares who gets
// past authorization with access, and which permission the service asked for.
// The requests are mostly empty: past authorization, a refusal of the
// request itself is what is expected.
func TestAccess_EveryRPC(t *testing.T) {
	w := newWired(t)
	token := func(user uuid.UUID) string {
		claims := identitytest.Claims(user, w.clock.Now())
		claims["phone"], claims["email"] = "6281234567890", "seseorang@contoh.com"
		return w.issuer.Sign(t, claims)
	}
	withoutRole := token(uuid.New())
	staff := map[identity.Role]string{}
	for _, role := range identity.Roles {
		user := uuid.New()
		dbtest.AddStaff(t, w.d, dbtest.DefaultTenantID, user, string(role))
		staff[role] = token(user)
	}

	const refusedNobody, refusedRole = "unauthenticated", "permission_denied"
	past := []string{"ok", "invalid_argument", "not_found", "failed_precondition"}
	for _, procedure := range servedRPCs() {
		a, ok := access[procedure]
		if !ok {
			t.Errorf("%s is not in access: say who may call it", procedure)
			continue
		}
		t.Run(strings.TrimPrefix(procedure, "/kuepreorder."), func(t *testing.T) {
			check := func(who, token string, want ...string) {
				t.Helper()
				if got := w.call(t, procedure, token, a.body); !slices.Contains(want, got) {
					t.Errorf("%s: %s, want %s (invalid_argument before authorization? give the RPC a body in access)", who, got, strings.Join(want, " or "))
				}
			}
			switch a.audience {
			case public:
				check("nobody", "", past...)
			case signedIn:
				check("nobody", "", refusedNobody)
				check("without a role", withoutRole, past...)
			case staffOnly:
				check("nobody", "", refusedNobody)
				before := len(w.denials(t))
				check("without a role", withoutRole, refusedRole)
				if got := w.denials(t)[before:]; len(got) != 1 || got[0] != a.needs.String() {
					t.Errorf("asked for %q, want %s once", got, a.needs)
				}
				for role, token := range staff {
					if slices.Contains(a.roles, role) {
						check(string(role), token, past...)
					} else {
						check(string(role), token, refusedRole)
					}
				}
			}
		})
	}
}
