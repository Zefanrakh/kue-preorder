package httpserver_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Zefanrakh/kue-preorder/internal/platform/httpserver"
)

// Two slots: two requests in flight, the third is turned away without
// reaching the handler, and a slot is free again once a request ends.
func TestLimitConcurrent(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls int
	var mu sync.Mutex
	h := httpserver.LimitConcurrent(2, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		entered <- struct{}{}
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	serve := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/kuepreorder.media.v1.MediaService/UploadImage", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		return rec
	}

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); serve() }()
		<-entered
	}
	if rec := serve(); rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "resource_exhausted") {
		t.Errorf("third request: %d %s, want 429 resource_exhausted", rec.Code, rec.Body)
	}
	release <- struct{}{}
	release <- struct{}{}
	wg.Wait()

	go func() { <-entered; release <- struct{}{} }()
	if rec := serve(); rec.Code != http.StatusOK {
		t.Errorf("after the others ended: %d, want 200", rec.Code)
	}
	if calls != 3 {
		t.Errorf("handler ran %d times, want 3: never for the refused request", calls)
	}
}
