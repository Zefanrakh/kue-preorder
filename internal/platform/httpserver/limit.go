package httpserver

import (
	"errors"
	"net/http"

	"connectrpc.com/connect"
)

// LimitConcurrent lets at most n requests through next at once and turns
// the rest away with Unavailable ("try again shortly") before their body is
// read. It bounds the memory a route with large requests, such as photo
// uploads, can take. Unavailable, not ResourceExhausted, which Connect
// already answers for a message over the size limit: the client can tell
// "wait" from "make it smaller".
func LimitConcurrent(n int, next http.Handler) http.Handler {
	slots := make(chan struct{}, n)
	errs := connect.NewErrorWriter()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
			next.ServeHTTP(w, r)
		default:
			// Closing the connection spares the server from reading the
			// unread body before it answers.
			w.Header().Set("Connection", "close")
			_ = errs.Write(w, r, connect.NewError(connect.CodeUnavailable, errors.New("busy, try again shortly")))
		}
	})
}
