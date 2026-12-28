package gateway

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"
)

// Serve one side of a pipe so the peer can leave even a tiny buffered write
// blocked. A TCP socket buffer would accept that write immediately.
type pipeListener struct{ conn net.Conn }

func (l *pipeListener) Accept() (net.Conn, error) {
	if l.conn == nil {
		return nil, io.EOF
	}
	c := l.conn
	l.conn = nil
	return c, nil
}
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{} }
func (l *pipeListener) Close() error   { return nil }

func TestHTTP1IdleDeadlineIncludesCleanup(t *testing.T) {
	for _, test := range []struct {
		name    string
		partial bool
		handle  http.HandlerFunc
	}{
		{"buffered response", false, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }},
		{"early rejection", true, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "denied", 401) }},
		{"early flush", true, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(401)
			_ = http.NewResponseController(w).Flush()
		}},
		{"early body close", true, func(w http.ResponseWriter, r *http.Request) { _ = r.Body.Close(); w.WriteHeader(401) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client, server := net.Pipe()
				defer client.Close()
				closed := make(chan struct{})
				s := http.Server{Handler: idleTimeout(test.handle, time.Second), ConnState: func(_ net.Conn, state http.ConnState) {
					if state == http.StateClosed {
						close(closed)
					}
				}}
				go s.Serve(&pipeListener{conn: server})
				request := "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"
				if test.partial {
					request = "POST / HTTP/1.1\r\nHost: example.test\r\nContent-Length: 16\r\n\r\nx"
				}
				if _, err := io.WriteString(client, request); err != nil {
					t.Fatal(err)
				}
				select {
				case <-closed:
				case <-time.After(4 * time.Second):
					t.Fatal("HTTP/1 cleanup blocked after idle deadline")
				}
			})
		})
	}
}

func TestUploadTimeoutReleasesAdmissionWhenBackendStopsReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, backend := net.Pipe()
		defer backend.Close()
		header := make(chan error, 1)
		go func() {
			_, err := http.ReadRequest(bufio.NewReader(backend))
			header <- err
			// No further reads. The transport blocks writing to this pipe.
		}()
		g := New(func(context.Context, string, string) (net.Conn, error) { return client, nil })
		defer g.CloseIdleConnections()
		g.upstreamBodyTimeout = time.Second
		g.Replace([]Route{{Domain: "public.test", Upstream: "http://backend.test", Enabled: true}})
		gate := NewAdmission(1)
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, "POST", "http://public.test/", bytes.NewReader(make([]byte, 128<<10)))
		w := httptest.NewRecorder()
		gate.Middleware(g).ServeHTTP(w, req)
		if err := <-header; err != nil {
			t.Fatal(err)
		}
		if ctx.Err() != nil || w.Code != http.StatusGatewayTimeout || len(gate.slots) != 0 {
			t.Fatalf("context=%v, response=%d, occupied=%d", ctx.Err(), w.Code, len(gate.slots))
		}
	})
}

func TestUploadProgressAndEarlyResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		upload := &upstreamUpload{ReadCloser: io.NopCloser(&slowReader{}), timeout: 5 * time.Millisecond, cancel: cancel}
		defer upload.stop()
		upload.progress()
		upload.gotResponse()
		// The client read takes longer than the upstream budget. Each actual
		// handoff to the transport still progresses within the allowed interval.
		for range 10 {
			if n, err := upload.Read(make([]byte, 1)); n != 1 || err != nil {
				t.Fatal(n, err)
			}
			time.Sleep(3 * time.Millisecond)
		}
		if ctx.Err() != nil {
			t.Fatal("progressing upload canceled")
		}
		upload.wroteRequest()
		time.Sleep(time.Minute)
		if ctx.Err() != nil {
			t.Fatal("upload timer canceled an active response")
		}
	})
}

func TestHTTP2UploadTimeoutIsPerStream(t *testing.T) {
	// Hold a sibling response open while the other stream's request fills its
	// flow-control window. Only the stream with the stalled upload should end.
	peers := make(chan string, 2)
	cancelled := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peers <- r.RemoteAddr
		if r.Method == http.MethodPost {
			select {
			case <-r.Context().Done():
				close(cancelled)
			case <-release:
			}
			return
		}
		_ = http.NewResponseController(w).Flush()
		select {
		case <-cancelled:
			_, _ = io.WriteString(w, "ok")
		case <-release:
		}
	}))
	server.EnableHTTP2 = true
	server.Config.HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerStream: 65535}
	server.StartTLS()
	defer server.Close()
	defer close(release)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	transport := upstreamTimeoutTransport{base: server.Client().Transport, timeout: 150 * time.Millisecond}
	get, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	sibling, err := transport.RoundTrip(get)
	if err != nil {
		t.Fatal(err)
	}
	defer sibling.Body.Close()
	if sibling.ProtoMajor != 2 {
		t.Fatalf("expected HTTP/2, got %s", sibling.Proto)
	}
	post, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, bytes.NewReader(make([]byte, 256<<10)))
	if resp, err := transport.RoundTrip(post); err != errUploadTimeout {
		if resp != nil {
			resp.Body.Close()
		}
		t.Fatalf("stalled upload returned %v, want upload timeout", err)
	}
	if body, err := io.ReadAll(sibling.Body); err != nil || string(body) != "ok" {
		t.Fatalf("sibling stream failed: %q, %v", body, err)
	}
	if first, second := <-peers, <-peers; first != second {
		t.Fatalf("expected shared connection, got %s and %s", first, second)
	}
}
