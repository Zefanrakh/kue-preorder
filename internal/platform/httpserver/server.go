// Package httpserver holds the HTTP plumbing shared by the API binary: health
// endpoints, middleware, and a server that shuts down gracefully.
package httpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"
)

const (
	readHeaderTimeout = 10 * time.Second
	// readTimeout bounds receiving a whole request, headers included. The
	// largest is a 5 MiB photo, 6.7 MiB in JSON (§9.10): it fits at 1 Mbit/s.
	// It bounds the client only: once the body is in, a handler may take
	// longer.
	readTimeout = time.Minute
	// writeTimeout runs from the end of the request's headers to the end of
	// the response, so it covers receiving the body and the handler's work
	// too: a photo that takes the whole readTimeout and then the 30 seconds
	// Storage may take still gets its answer. It does not stop the handler:
	// the answer of one that outlives it is lost and the connection closes
	// when it returns, but its work is committed, unless the client hung up
	// first, which cancels the request. The client learns which by asking
	// again.
	writeTimeout    = 2 * time.Minute
	idleTimeout     = 2 * time.Minute
	shutdownTimeout = 15 * time.Second
)

// New returns a server with timeouts that protect against slow clients: each
// connection is held for a bounded time, whatever the client sends or fails
// to read (§22).
func New(handler http.Handler, logger *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           plainBodyTimeout(handler),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}
}

// plainBodyTimeout makes a body cut by readTimeout fail with
// os.ErrDeadlineExceeded alone. The error from net names the addresses of the
// server and its proxy, and Connect repeats a failed read to the client.
// It wraps the body in a copy of the request: net/http looks at the type of
// its own request's body to decide whether the connection may be reused, and
// Go up to 1.26.10 took what was left of a wrapped one for new requests.
func plainBodyTimeout(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := *r
		r2.Body = timeoutBody{r.Body}
		next.ServeHTTP(w, &r2)
	})
}

type timeoutBody struct{ io.ReadCloser }

func (b timeoutBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		err = os.ErrDeadlineExceeded
	}
	return n, err
}

// Run serves on ln until ctx is cancelled, then gives in-flight requests up to
// shutdownTimeout to finish. It returns nil after a clean shutdown.
func Run(ctx context.Context, srv *http.Server, ln net.Listener) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	select {
	case err := <-errc:
		return fmt.Errorf("serve %s: %w", ln.Addr(), err)
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shut down http server: %w", err)
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve %s: %w", ln.Addr(), err)
	}
	return nil
}
