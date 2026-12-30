package rpcerr_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	validationv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/validation/v1"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/rpcerr"
)

func TestWrap_Codes(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want connect.Code
	}{
		{"invalid input", &apperr.ValidationError{Fields: map[string]string{"name": "x"}}, connect.CodeInvalidArgument},
		{"conflict", &apperr.ValidationError{Fields: map[string]string{"sku": "x"}, Conflict: true}, connect.CodeAlreadyExists},
		{"wrapped not found", fmt.Errorf("load: %w", apperr.ErrNotFound), connect.CodeNotFound},
		{"forbidden", apperr.ErrForbidden, connect.CodePermissionDenied},
		{"unauthenticated", apperr.ErrUnauthenticated, connect.CodeUnauthenticated},
		{"wrapped unavailable", fmt.Errorf("%w: store photo: timeout", apperr.ErrUnavailable), connect.CodeUnavailable},
		{"anything else", errors.New("boom"), connect.CodeInternal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rpcerr.Wrap(t.Context(), slog.New(slog.DiscardHandler), tt.err, nil)
			if connect.CodeOf(got) != tt.want {
				t.Errorf("code = %v, want %v", connect.CodeOf(got), tt.want)
			}
		})
	}
}

func TestWrap_RenamesFields(t *testing.T) {
	err := rpcerr.Wrap(t.Context(), slog.New(slog.DiscardHandler), &apperr.ValidationError{
		Fields: map[string]string{"params": "Parameter resep tidak valid.", "waste_factor": "Faktor susut minimal 1."},
	}, map[string]string{"params": "params_json"})

	var cerr *connect.Error
	if !errors.As(err, &cerr) || len(cerr.Details()) != 1 {
		t.Fatalf("error = %v, want one detail", err)
	}
	v, derr := cerr.Details()[0].Value()
	fe, ok := v.(*validationv1.FieldErrors)
	if derr != nil || !ok {
		t.Fatalf("detail = %v (%v), want FieldErrors", v, derr)
	}
	want := map[string]string{"params_json": "Parameter resep tidak valid.", "waste_factor": "Faktor susut minimal 1."}
	if !maps.Equal(fe.GetFields(), want) {
		t.Errorf("fields = %v, want %v", fe.GetFields(), want)
	}
}

// Unexpected errors can hold SQL or connection details: they go to the log
// (and Sentry, at ERROR), never to the client.
func TestWrap_HidesAndLogsUnexpectedErrors(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))

	err := rpcerr.Wrap(t.Context(), logger, errors.New(`relation "products" does not exist`), nil)

	if strings.Contains(err.Error(), "products") {
		t.Errorf("client sees %q, want no detail", err)
	}
	if !strings.Contains(logs.String(), `"level":"ERROR"`) || !strings.Contains(logs.String(), `relation \"products\" does not exist`) {
		t.Errorf("log = %s, want the detail at ERROR", logs.String())
	}
}

// A refusal says which permission it was in the log, below ERROR because it
// is routine, and not to the client.
func TestWrap_LogsTheRefusedPermission(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))

	err := rpcerr.Wrap(t.Context(), logger, fmt.Errorf("%w: needs orders.cancel", apperr.ErrForbidden), nil)

	if connect.CodeOf(err) != connect.CodePermissionDenied || strings.Contains(err.Error(), "orders.cancel") {
		t.Errorf("client sees %v, want PermissionDenied without the permission", err)
	}
	if !strings.Contains(logs.String(), `"level":"INFO"`) || !strings.Contains(logs.String(), "needs orders.cancel") {
		t.Errorf("log = %s, want the permission at INFO", logs.String())
	}
}

// A role that would do, signed in too weakly, is told what to do next: the
// client acts on the reason. The permission stays in the log.
func TestWrap_DeniedCarriesItsReason(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))

	err := rpcerr.Wrap(t.Context(), logger, fmt.Errorf("%w: needs orders.cancel",
		&apperr.DeniedError{Reason: "mfa_required", Message: "Masukkan kode dulu."}), nil)

	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Code() != connect.CodePermissionDenied || cerr.Message() != "Masukkan kode dulu." || len(cerr.Details()) != 1 {
		t.Fatalf("error = %v, want PermissionDenied with the message and one detail", err)
	}
	v, _ := cerr.Details()[0].Value()
	if p, ok := v.(*validationv1.Precondition); !ok || p.GetReason() != "mfa_required" {
		t.Errorf("detail = %v, want the reason", v)
	}
	if !strings.Contains(logs.String(), `"level":"INFO"`) || !strings.Contains(logs.String(), "needs orders.cancel") {
		t.Errorf("log = %s, want the permission at INFO", logs.String())
	}
}

// A dependency that is down hides its detail from the client too, and is
// logged at ERROR so someone looks.
func TestWrap_UnavailableIsLoggedAndHidden(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))

	err := rpcerr.Wrap(t.Context(), logger, fmt.Errorf("%w: store products/x.jpg: HTTP 503 at abc.supabase.co", apperr.ErrUnavailable), nil)

	if connect.CodeOf(err) != connect.CodeUnavailable || strings.Contains(err.Error(), "supabase") {
		t.Errorf("client sees %v, want Unavailable without detail", err)
	}
	if !strings.Contains(logs.String(), `"level":"ERROR"`) || !strings.Contains(logs.String(), "HTTP 503") {
		t.Errorf("log = %s, want the detail at ERROR", logs.String())
	}
}

// A client that goes away, such as a tab closed during an upload, is not
// an outage: Canceled, logged below ERROR, even when the cancel surfaced as
// a failed call to Storage. A canceled call while the client is still there
// stays an error.
func TestWrap_ClientCanceled(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := rpcerr.Wrap(ctx, logger, fmt.Errorf("%w: store x: %w", apperr.ErrUnavailable, context.Canceled), nil)
	if connect.CodeOf(err) != connect.CodeCanceled || strings.Contains(logs.String(), `"level":"ERROR"`) {
		t.Errorf("client gone: %v, log %s; want Canceled below ERROR", err, logs.String())
	}

	logs.Reset()
	err = rpcerr.Wrap(t.Context(), logger, fmt.Errorf("%w: store x: %w", apperr.ErrUnavailable, context.Canceled), nil)
	if connect.CodeOf(err) != connect.CodeUnavailable || !strings.Contains(logs.String(), `"level":"ERROR"`) {
		t.Errorf("client still there: %v, log %s; want Unavailable at ERROR", err, logs.String())
	}
}

func TestIDs(t *testing.T) {
	id := uuid.New()
	var p rpcerr.IDs

	if got := p.Parse("id", id.String()); got != id {
		t.Errorf("parse(valid) = %v, want %v", got, id)
	}
	if got := p.Parse("product_id", ""); got != uuid.Nil {
		t.Errorf("parse(empty) = %v, want uuid.Nil", got)
	}
	if err := p.Err(); err != nil {
		t.Fatalf("err() = %v after valid and empty IDs, want nil", err)
	}

	p.Parse("supplier_id", "toko")
	p.Parse("ingredient_id", "12345")
	var v *apperr.ValidationError
	if err := p.Err(); !errors.As(err, &v) || len(v.Fields) != 2 || v.Fields["supplier_id"] == "" || v.Fields["ingredient_id"] == "" {
		t.Errorf("err() = %v, want both malformed fields", p.Err())
	}
}

func TestWrap_PreconditionCarriesItsReason(t *testing.T) {
	err := rpcerr.Wrap(t.Context(), slog.New(slog.DiscardHandler), fmt.Errorf("place order: %w",
		&apperr.PreconditionError{Reason: "phone_required", Message: "Masuk dengan nomor WhatsApp dulu."}), nil)

	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Code() != connect.CodeFailedPrecondition || cerr.Message() != "Masuk dengan nomor WhatsApp dulu." {
		t.Fatalf("error = %v, want FailedPrecondition with the message", err)
	}
	v, _ := cerr.Details()[0].Value()
	if p, ok := v.(*validationv1.Precondition); !ok || p.GetReason() != "phone_required" {
		t.Errorf("detail = %v, want the reason", v)
	}
	if !errors.Is(&apperr.PreconditionError{}, apperr.ErrFailedPrecondition) {
		t.Error("a PreconditionError is not ErrFailedPrecondition")
	}
}
