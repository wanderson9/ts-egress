package gateway

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"
)

func TestUpstreamIdleBodyReleasesAdmissionSlot(t *testing.T) {
	gate := NewAdmission(1)
	occupied := make(chan int, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		occupied <- len(gate.slots)
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer backend.Close()
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	g := New(dial)
	g.upstreamBodyTimeout = 30 * time.Millisecond
	g.replace([]Route{{Domain: "public.test", Upstream: backend.URL, Enabled: true}})
	server := httptest.NewServer(IdleTimeout(gate.Middleware(g)))
	defer server.Close()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		req, _ := http.NewRequest(http.MethodGet, server.URL, nil)
		req.Host = "public.test"
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	select {
	case n := <-occupied:
		if n != 1 {
			t.Fatalf("expected one occupied admission slot, got %d", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("request did not reach backend")
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("stalled response held admission slot")
	}
	if len(gate.slots) != 0 {
		t.Fatalf("admission slots still occupied: %d", len(gate.slots))
	}
}

func TestUpstreamIdleBodyTimeoutAndProgress(t *testing.T) {
	// With real time the scheduler could delay a 10 ms read past the 15 ms
	// timeout. Exercise both sides of the deadline on the same virtual clock.
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		body := &upstreamIdleBody{ReadCloser: io.NopCloser(&slowReader{}), timeout: 15 * time.Millisecond, cancel: cancel}
		defer body.Close()
		buf := make([]byte, 1)
		for range 8 {
			n, err := body.Read(buf)
			if err != nil || n != 1 || ctx.Err() != nil {
				t.Fatalf("Read = %q, %v, context %v; want one byte", buf[:n], err, ctx.Err())
			}
		}
		body.timeout = 5 * time.Millisecond
		if n, err := body.Read(buf); n != 0 || !isUpstreamBodyTimeout(err) || ctx.Err() != context.Canceled {
			t.Fatalf("late read = %d, %v, context %v; want timeout and cancellation", n, err, ctx.Err())
		}
	})
}

type slowReader struct{}

func (*slowReader) Read(p []byte) (int, error) {
	time.Sleep(10 * time.Millisecond)
	return copy(p, "x"), nil
}

func TestHTTP2ResponseIdleTimeoutIsPerStreamAndProgressHasNoLifetimeCap(t *testing.T) {
	connections := make(chan string, 2)
	backend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("upstream protocol = %s, want HTTP/2", r.Proto)
		}
		connections <- r.RemoteAddr
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		if r.URL.Path == "/stall" {
			<-r.Context().Done()
			return
		}
		for i := 0; i < 8; i++ {
			_, _ = io.WriteString(w, "x")
			w.(http.Flusher).Flush()
			time.Sleep(20 * time.Millisecond)
		}
	}))
	backend.EnableHTTP2 = true
	backend.StartTLS()
	defer backend.Close()
	trusted := backend.Client().Transport.(*http.Transport).TLSClientConfig
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	g := New(dial)
	g.upstreamBodyTimeout = 70 * time.Millisecond
	g.transport.TLSClientConfig = trusted.Clone()
	g.transport.TLSClientConfig.NextProtos = []string{"h2", "http/1.1"}
	g.replace([]Route{{Domain: "public.test", Upstream: backend.URL, Enabled: true}})
	gate := NewAdmission(2)
	proxy := httptest.NewServer(IdleTimeout(gate.Middleware(g)))
	defer proxy.Close()
	transport := &http.Transport{ForceAttemptHTTP2: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	request := func(path string) (*http.Response, error) {
		req, _ := http.NewRequest(http.MethodGet, proxy.URL+path, nil)
		req.Host = "public.test"
		return client.Do(req)
	}
	stall, err := request("/stall")
	if err != nil {
		t.Fatal(err)
	}
	defer stall.Body.Close()
	progress, err := request("/progress")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(progress.Body)
	_ = progress.Body.Close()
	if err != nil || string(data) != "xxxxxxxx" {
		t.Fatalf("progress body %q, err %v", data, err)
	}
	if first, second := <-connections, <-connections; first != second {
		t.Fatalf("streams used separate connections: %s and %s", first, second)
	}
	// The stalled response may already have timed out while the progressing
	// response completed; either state proves the active sibling stayed usable.
	_, err = io.ReadAll(stall.Body)
	if err == nil {
		t.Fatal("stalled HTTP/2 stream unexpectedly completed without timeout")
	}
}
