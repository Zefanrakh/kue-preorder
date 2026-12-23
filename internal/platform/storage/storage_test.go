package storage_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Zefanrakh/kue-preorder/internal/platform/storage"
)

// fakeStorage records the last request and answers with status and body.
type fakeStorage struct {
	status int
	body   string
	got    *http.Request
	sent   []byte
}

func (f *fakeStorage) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.got = r.Clone(r.Context())
		f.sent, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, f.body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestPut(t *testing.T) {
	f := &fakeStorage{status: http.StatusOK, body: `{"Key":"products/t/a.jpg","Id":"1"}`}
	srv := f.server(t)
	c := storage.New(storage.Config{URL: srv.URL + "/", Key: "sb_secret_abc"}, nil)

	if err := c.Put(t.Context(), "products", "t/a.jpg", "image/jpeg", "max-age=31536000", []byte("jpeg bytes")); err != nil {
		t.Fatal(err)
	}
	r := f.got
	if r.Method != http.MethodPost || r.URL.Path != "/storage/v1/object/products/t/a.jpg" {
		t.Errorf("request = %s %s, want POST /storage/v1/object/products/t/a.jpg", r.Method, r.URL.Path)
	}
	for header, want := range map[string]string{
		"Content-Type": "image/jpeg", "Cache-Control": "max-age=31536000", "X-Upsert": "false", "Apikey": "sb_secret_abc",
	} {
		if got := r.Header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if string(f.sent) != "jpeg bytes" {
		t.Errorf("body = %q, want the bytes as they are", f.sent)
	}
}

// A new secret key is not a JWT: as a bearer token the gateway would reject
// it. The legacy service_role key is a JWT and goes in both headers.
func TestKeyHeaders(t *testing.T) {
	tests := []struct {
		key, wantAuth string
	}{
		{"sb_secret_abc", ""},
		{"eyJhbGciOiJIUzI1NiJ9.eyJyb2xlIjoic2VydmljZV9yb2xlIn0.sig", "Bearer eyJhbGciOiJIUzI1NiJ9.eyJyb2xlIjoic2VydmljZV9yb2xlIn0.sig"},
	}
	for _, tt := range tests {
		f := &fakeStorage{status: http.StatusOK, body: `{}`}
		c := storage.New(storage.Config{URL: f.server(t).URL, Key: tt.key}, nil)
		if err := c.Put(t.Context(), "products", "t/a.png", "image/png", "no-store", []byte("x")); err != nil {
			t.Fatal(err)
		}
		if got := f.got.Header.Get("Authorization"); got != tt.wantAuth {
			t.Errorf("key %.10s…: Authorization = %q, want %q", tt.key, got, tt.wantAuth)
		}
		if got := f.got.Header.Get("apikey"); got != tt.key {
			t.Errorf("key %.10s…: apikey = %q, want the key", tt.key, got)
		}
	}
}

func TestSignedURL(t *testing.T) {
	f := &fakeStorage{status: http.StatusOK, body: `{"signedURL":"/object/sign/payment-proofs/t/a.jpg?token=xyz"}`}
	srv := f.server(t)
	c := storage.New(storage.Config{URL: srv.URL, Key: "sb_secret_abc"}, nil)

	got, err := c.SignedURL(t.Context(), "payment-proofs", "t/a.jpg", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if want := srv.URL + "/storage/v1/object/sign/payment-proofs/t/a.jpg?token=xyz"; got != want {
		t.Errorf("url = %q, want %q", got, want)
	}
	if f.got.Method != http.MethodPost || f.got.URL.Path != "/storage/v1/object/sign/payment-proofs/t/a.jpg" {
		t.Errorf("request = %s %s", f.got.Method, f.got.URL.Path)
	}
	var body map[string]int
	if err := json.Unmarshal(f.sent, &body); err != nil || body["expiresIn"] != 300 {
		t.Errorf("body = %s, want expiresIn 300", f.sent)
	}
}

// Storage's own error code and message reach the log; the key never does.
func TestErrors(t *testing.T) {
	f := &fakeStorage{status: http.StatusBadRequest, body: `{"statusCode":"404","error":"Bucket not found","message":"Bucket not found"}`}
	c := storage.New(storage.Config{URL: f.server(t).URL, Key: "sb_secret_abc"}, nil)

	err := c.Put(t.Context(), "products", "t/a.jpg", "image/jpeg", "no-store", []byte("x"))
	var apiErr *storage.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest || apiErr.Code != "404" || !strings.Contains(apiErr.Message, "Bucket not found") {
		t.Fatalf("error = %v, want an APIError with Storage's code and message", err)
	}
	if strings.Contains(err.Error(), "sb_secret_abc") {
		t.Errorf("error %q holds the key", err)
	}

	f.status, f.body = http.StatusBadGateway, "<html>bad gateway</html>"
	if err := c.Put(t.Context(), "products", "t/a.jpg", "image/jpeg", "no-store", []byte("x")); !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadGateway {
		t.Errorf("error = %v, want an APIError for a body that is not JSON", err)
	}
}

func TestSignedURL_RefusesAnUnexpectedAnswer(t *testing.T) {
	for _, body := range []string{`{}`, `{"signedURL":"https://elsewhere.example/x?token=1"}`, `{"signedURL":"/object/sign/b/p"}`, `not json`} {
		f := &fakeStorage{status: http.StatusOK, body: body}
		c := storage.New(storage.Config{URL: f.server(t).URL, Key: "sb_secret_abc"}, nil)
		if got, err := c.SignedURL(t.Context(), "payment-proofs", "t/a.jpg", time.Minute); err == nil {
			t.Errorf("answer %s: url = %q, want an error", body, got)
		}
	}
}

// Delete asks Storage to remove one object by its path, with the key in the
// header; an object already gone is no error, and Storage's errors come
// back without the key.
func TestDelete(t *testing.T) {
	f := &fakeStorage{status: http.StatusOK, body: `[{"name":"t/a.jpg","bucket_id":"products"}]`}
	c := storage.New(storage.Config{URL: f.server(t).URL, Key: "sb_secret_abc"}, nil)

	if err := c.Delete(t.Context(), "products", "t/a.jpg"); err != nil {
		t.Fatal(err)
	}

	r := f.got
	if r.Method != http.MethodDelete || r.URL.Path != "/storage/v1/object/products" {
		t.Errorf("request = %s %s, want DELETE /storage/v1/object/products", r.Method, r.URL.Path)
	}
	if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Apikey") != "sb_secret_abc" || r.Header.Get("Authorization") != "" {
		t.Errorf("headers = %v, want JSON with the new key in apikey only", r.Header)
	}
	var body map[string][]string
	if err := json.Unmarshal(f.sent, &body); err != nil || len(body["prefixes"]) != 1 || body["prefixes"][0] != "t/a.jpg" {
		t.Errorf("body = %s, want prefixes [t/a.jpg]", f.sent)
	}

	f.body = `[]` // gone already
	if err := c.Delete(t.Context(), "products", "t/a.jpg"); err != nil {
		t.Errorf("deleting a missing object: %v, want no error", err)
	}
	f.status, f.body = http.StatusForbidden, `{"statusCode":"403","error":"Unauthorized","message":"new row violates row-level security policy"}`
	var apiErr *storage.APIError
	if err := c.Delete(t.Context(), "products", "t/a.jpg"); !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden || strings.Contains(err.Error(), "sb_secret_abc") {
		t.Errorf("error = %v, want an APIError without the key", err)
	}
	f.status, f.body = http.StatusOK, `{"message":"not a list"}`
	if err := c.Delete(t.Context(), "products", "t/a.jpg"); err == nil {
		t.Error("an answer that is not a list was taken for a delete")
	}
}
