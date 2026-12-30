//go:build integration

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	validationv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/validation/v1"
	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/identity/identitytest"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

// How a caller is refused before the service does anything.
const (
	refusedNobody = "unauthenticated"
	refusedRole   = "permission_denied"
	refusedNoMFA  = "permission_denied: mfa_required"
)

// call sends body to procedure as JSON and returns the Connect code it is
// answered with, "ok" for a success. A PermissionDenied that says why, which
// a client can act on, is "permission_denied: <reason>".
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
		Code    string `json:"code"`
		Details []struct {
			Type  string `json:"type"`
			Value string `json:"value"`
		} `json:"details"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil || answer.Code == "" {
		t.Fatalf("%s: HTTP %d without a Connect error: is it served? %s", procedure, res.StatusCode, raw)
	}
	if answer.Code != refusedRole || len(answer.Details) == 0 {
		return answer.Code
	}
	value, err := base64.RawStdEncoding.DecodeString(answer.Details[0].Value)
	noErr(t, err)
	var why validationv1.Precondition
	noErr(t, proto.Unmarshal(value, &why))
	return answer.Code + ": " + why.GetReason()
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
// customer without a role, and as each staff role with and without a second
// factor, and compares who gets past authorization with access, and which
// permission the service asked for.
// The requests are mostly empty: past authorization, a refusal of the
// request itself is what is expected.
func TestAccess_EveryRPC(t *testing.T) {
	w := newWired(t)
	token := func(user uuid.UUID, aal string) string {
		claims := identitytest.Claims(user, w.clock.Now())
		claims["aal"] = aal
		claims["phone"], claims["email"] = "6281234567890", "seseorang@contoh.com"
		return w.issuer.Sign(t, claims)
	}
	withoutRole := token(uuid.New(), "aal2") // a second factor is no role
	password, mfa := map[identity.Role]string{}, map[identity.Role]string{}
	for _, role := range identity.Roles {
		user := uuid.New()
		dbtest.AddStaff(t, w.d, dbtest.DefaultTenantID, user, string(role))
		password[role], mfa[role] = token(user, "aal1"), token(user, "aal2")
	}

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
				for _, role := range identity.Roles {
					onPassword := past
					switch {
					case !slices.Contains(a.roles, role):
						check(string(role), password[role], refusedRole)
						check(string(role)+" with a second factor", mfa[role], refusedRole)
						continue
					case a.mfa:
						onPassword = []string{refusedNoMFA}
					}
					check(string(role)+" on a password alone", password[role], onPassword...)
					check(string(role)+" with a second factor", mfa[role], past...)
				}
			}
		})
	}
}
