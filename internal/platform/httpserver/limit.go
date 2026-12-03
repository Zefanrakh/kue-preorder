package httpserver

import (
	"errors"
	"net/http"

	"connectrpc.com/connect"
)

// LimitConcurrent lets at most n requests through next at once and turns
// the rest away with ResourceExhausted before their body is read. It bounds
// the memory a route with large requests, such as photo uploads, can take.
func LimitConcurrent(n int, next http.Handler) http.Handler {
	slots := make(chan struct{}, n)
	errs := connect.NewErrorWriter()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
			next.ServeHTTP(w, r)
		default:
			_ = errs.Write(w, r, connect.NewError(connect.CodeResourceExhausted, errors.New("too many requests at once, try again shortly")))
		}
	})
}
