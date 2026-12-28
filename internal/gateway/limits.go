package gateway

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// PublicIdleTimeout bounds stalled transfers, not total stream lifetime.
// WebSocket clients must send a ping or other traffic within this interval.
const PublicIdleTimeout = 60 * time.Second

func IdleTimeout(next http.Handler) http.Handler {
	return idleTimeout(next, PublicIdleTimeout)
}

func idleTimeout(next http.Handler, timeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := &idleWriter{ResponseWriter: w, controller: http.NewResponseController(w), timeout: timeout, http1: r.ProtoMajor == 1}
		if r.Body != nil && r.Body != http.NoBody {
			out.body = &idleBody{ReadCloser: r.Body, controller: out.controller, timeout: timeout}
			r.Body = out.body
		}
		defer out.finish()
		next.ServeHTTP(out, r)
	})
}

type idleBody struct {
	io.ReadCloser
	controller *http.ResponseController
	timeout    time.Duration
	mu         sync.Mutex
	active     int
	finished   bool
}

// The transport may close the body during a read. HTTP/1 can also drain
// unread input inside a response write. Keep the deadline until the last
// overlapping operation returns, without extending an already blocked read.
func (b *idleBody) begin() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.finished && b.active == 0 {
		_ = b.controller.SetReadDeadline(time.Now().Add(b.timeout))
	}
	b.active++
}

func (b *idleBody) end() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.active--
	if !b.finished && b.active == 0 {
		_ = b.controller.SetReadDeadline(time.Time{})
	}
}

func (b *idleBody) Read(p []byte) (int, error) {
	b.begin()
	defer b.end()
	return b.ReadCloser.Read(p)
}

func (b *idleBody) Close() error {
	b.begin()
	defer b.end()
	return b.ReadCloser.Close()
}

type idleWriter struct {
	http.ResponseWriter
	controller *http.ResponseController
	timeout    time.Duration
	body       *idleBody
	http1      bool
	hijacked   bool
}

func (w *idleWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *idleWriter) finish() {
	if w.body != nil {
		// A late transport Close must never touch a recycled response writer.
		w.body.mu.Lock()
		w.body.finished = true
		w.body.mu.Unlock()
	}
	if w.hijacked {
		return
	}
	var deadline time.Time
	if w.http1 {
		// net/http flushes buffered responses and closes the original request
		// body after ServeHTTP returns, then resets deadlines for keep-alive.
		deadline = time.Now().Add(w.timeout)
	}
	_ = w.controller.SetReadDeadline(deadline)
	_ = w.controller.SetWriteDeadline(deadline)
}

func (w *idleWriter) beginWrite() {
	if w.http1 && w.body != nil {
		w.body.begin()
	}
	_ = w.controller.SetWriteDeadline(time.Now().Add(w.timeout))
}

func (w *idleWriter) endWrite() {
	_ = w.controller.SetWriteDeadline(time.Time{})
	if w.http1 && w.body != nil {
		w.body.end()
	}
}

func (w *idleWriter) WriteHeader(status int) {
	// Informational responses can be flushed immediately.
	if status < 200 {
		w.beginWrite()
		defer w.endWrite()
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *idleWriter) Write(p []byte) (int, error) {
	w.beginWrite()
	defer w.endWrite()
	return w.ResponseWriter.Write(p)
}
func (w *idleWriter) FlushError() error {
	w.beginWrite()
	defer w.endWrite()
	return w.controller.Flush()
}
func (w *idleWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := w.controller.Hijack()
	if err != nil {
		return nil, nil, err
	}
	w.hijacked = true
	// ReverseProxy writes the upgrade response through the original buffered
	// writer before copying through conn, so bound that first flush as well.
	_ = conn.SetWriteDeadline(time.Now().Add(w.timeout))
	return &idleConn{Conn: conn, timeout: w.timeout}, rw, nil
}

type idleConn struct {
	net.Conn
	timeout time.Duration
}

func (c *idleConn) Read(p []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(c.timeout))
	return c.Conn.Read(p)
}
func (c *idleConn) Write(p []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(c.timeout))
	return c.Conn.Write(p)
}
