package httpserver_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Zefanrakh/kue-preorder/internal/platform/httpserver"
)

// pipeListener hands out in-memory connections, so that a synctest bubble's
// clock drives the server's own timeouts: the tests below wait minutes
// without taking any.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error { close(l.closed); return nil }

func (l *pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "pipe", Net: "unix"} }

// dial serves h as production does, New and Run, until the test ends, and
// returns the client's side of one connection to it. Call it in a bubble.
func dial(t *testing.T, h http.HandlerFunc) net.Conn {
	t.Helper()
	ln := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- httpserver.Run(ctx, httpserver.New(h, discardLogger()), ln) }()
	client, server := net.Pipe()
	ln.conns <- server
	t.Cleanup(func() {
		_ = client.Close()
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run() error = %v, want nil", err)
		}
	})
	return client
}

// send starts writing a POST whose body arrives in equal chunks, one every
// pause. It stops when the server hangs up, and the test waits for that.
func send(t *testing.T, c net.Conn, chunk, chunks int, pause time.Duration) {
	t.Helper()
	stopped := make(chan struct{})
	t.Cleanup(func() { <-stopped })
	go func() {
		defer close(stopped)
		_, err := fmt.Fprintf(c, "POST / HTTP/1.1\r\nHost: api\r\nContent-Length: %d\r\n\r\n", chunk*chunks)
		body := strings.Repeat("x", chunk)
		for i := 0; i < chunks && err == nil; i++ {
			time.Sleep(pause)
			_, err = io.WriteString(c, body)
		}
	}()
}

// A client that keeps its body trickling in is cut: the handler's read fails
// and the connection closes, instead of both being held for as long as the
// client likes. The error names no address, since Connect repeats it to the
// client.
func TestNew_CutsABodyThatNeverFinishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		readErr := make(chan error, 1)
		c := dial(t, func(w http.ResponseWriter, r *http.Request) {
			_, err := io.Copy(io.Discard, r.Body)
			readErr <- err
			w.WriteHeader(http.StatusRequestTimeout)
		})
		start := time.Now()              //nolint:forbidigo // the bubble's clock
		send(t, c, 1, 1000, time.Second) // 1000 seconds in all

		if _, err := io.ReadAll(c); err != nil { // until the server hangs up
			t.Errorf("reading the answer: %v", err)
		}

		if err := <-readErr; !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("body read error = %v, want a deadline exceeded", err)
		} else if got, want := err.Error(), os.ErrDeadlineExceeded.Error(); got != want {
			t.Errorf("body read error = %q, want only %q", got, want)
		}
		if held := time.Since(start); held > 61*time.Second { //nolint:forbidigo // the bubble's clock
			t.Errorf("the connection was held for %v, want about a minute", held)
		}
	})
}

// net/http decides by its own request's body whether the connection may be
// reused, so the server must hand on a copy and leave that one as it is.
func TestNew_LeavesTheServersRequestAlone(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader("isi"))
	body := req.Body
	var got string
	srv := httpserver.New(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		got = string(b)
	}), discardLogger())

	srv.Handler.ServeHTTP(httptest.NewRecorder(), req)

	if got != "isi" || req.Body != body {
		t.Errorf("handler read %q, the server's request kept its body: %v; want \"isi\" and true", got, req.Body == body)
	}
}

// The largest photo (§9.10: 5 MiB, a third more in JSON) over a slow mobile
// uplink of 1 Mbit/s, stored by a slow Storage: the owner still gets the
// answer, although it comes later than the time to read the body.
func TestNew_LetsASlowPhotoUploadThrough(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			chunk  = 125_000 // bytes a second
			chunks = 56      // 7 MB
			store  = 30 * time.Second
		)
		var ctxErr error
		c := dial(t, func(w http.ResponseWriter, r *http.Request) {
			n, err := io.Copy(io.Discard, r.Body)
			if err != nil || n != chunk*chunks {
				t.Errorf("read %d bytes, error %v; want all of them", n, err)
			}
			time.Sleep(store)
			ctxErr = r.Context().Err()
			w.WriteHeader(http.StatusOK)
		})
		send(t, c, chunk, chunks, time.Second)

		res, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatalf("no answer: %v", err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Errorf("status = %d, want 200", res.StatusCode)
		}
		if ctxErr != nil {
			t.Errorf("the request's context ended while it was being served: %v", ctxErr)
		}
	})
}

// A client that asks for a response and never reads it is cut as well.
func TestNew_CutsAClientThatDoesNotReadItsResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		writeErr := make(chan error, 1)
		start := time.Now() //nolint:forbidigo // the bubble's clock
		c := dial(t, func(w http.ResponseWriter, _ *http.Request) {
			_, err := w.Write(make([]byte, 1<<20))
			writeErr <- err
		})
		if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: api\r\n\r\n"); err != nil {
			t.Fatal(err)
		}

		select {
		case err := <-writeErr:
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("write error = %v, want a deadline exceeded", err)
			}
		case <-time.After(time.Hour):
			t.Fatal("the response was still being written after an hour")
		}
		if held := time.Since(start); held > 121*time.Second { //nolint:forbidigo // the bubble's clock
			t.Errorf("the connection was held for %v, want about two minutes", held)
		}
	})
}
