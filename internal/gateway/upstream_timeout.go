package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"
)

// observedUpstreamBody records only terminal read failures. EOF is normal, and
// an already-canceled downstream request must not be reported as backend error.
type observedUpstreamBody struct {
	measuredBody
	failed func(error)
	once   sync.Once
}

func (b *observedUpstreamBody) Read(p []byte) (int, error) {
	n, err := b.measuredBody.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && b.failed != nil {
		b.once.Do(func() { b.failed(err) })
	}
	return n, err
}

type observedDuplex struct {
	measuredDuplex
	observed *observedUpstreamBody
}

func (b *observedDuplex) Read(p []byte) (int, error) { return b.observed.Read(p) }

func isUpstreamBodyTimeout(err error) bool {
	var timeout upstreamBodyTimeoutError
	return errors.As(err, &timeout)
}

// upstreamBodyIdleTimeout bounds stalled transfers, not stream age.
const upstreamBodyIdleTimeout = PublicIdleTimeout

// Give each request a private cancellation context. Timing out a transfer
// cancels its HTTP/2 stream while leaving the shared connection available.
type upstreamTimeoutTransport struct {
	base    http.RoundTripper
	timeout time.Duration
}

func (t upstreamTimeoutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancelCause := context.WithCancelCause(req.Context())
	out := req.Clone(ctx)
	var upload *upstreamUpload
	if out.Body != nil && out.Body != http.NoBody {
		upload = &upstreamUpload{ReadCloser: out.Body, timeout: t.timeout, cancel: cancelCause}
		out.Body = upload
		out = out.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			GotConn:      func(httptrace.GotConnInfo) { upload.progress() },
			WroteRequest: func(httptrace.WroteRequestInfo) { upload.wroteRequest() },
		}))
	}
	cancel := func() {
		if upload != nil {
			upload.stop()
		}
		cancelCause(nil)
	}
	resp, err := t.base.RoundTrip(out)
	if err != nil {
		cancel()
		if context.Cause(ctx) == errUploadTimeout {
			return nil, errUploadTimeout
		}
		return nil, err
	}
	if resp.Body == nil || resp.Body == http.NoBody {
		cancel()
		return resp, nil
	}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		if upload != nil {
			upload.stop()
		}
		if duplex, ok := resp.Body.(io.ReadWriteCloser); ok {
			resp.Body = &cancelOnCloseBody{ReadWriteCloser: duplex, cancel: cancel}
		} else {
			cancel()
		}
		return resp, nil
	}
	if upload != nil {
		upload.gotResponse()
	}
	resp.Body = &upstreamIdleBody{ReadCloser: resp.Body, timeout: t.timeout, cancel: cancel}
	return resp, nil
}

var errUploadTimeout = upstreamUploadTimeoutError{}

type upstreamUploadTimeoutError struct{}

func (upstreamUploadTimeoutError) Error() string   { return "upstream request body idle timeout" }
func (upstreamUploadTimeoutError) Timeout() bool   { return true }
func (upstreamUploadTimeoutError) Temporary() bool { return true }

// ResponseHeaderTimeout starts only after the request has been written. Bound
// the intervals in which the transport holds body bytes but does not request
// more. A slow client is handled separately by the public read deadline.
type upstreamUpload struct {
	io.ReadCloser
	timeout time.Duration
	cancel  context.CancelCauseFunc

	mu       sync.Mutex
	deadline time.Time
	timer    *time.Timer
	written  bool
	replied  bool
	stopped  bool
}

func (u *upstreamUpload) Read(p []byte) (int, error) {
	u.mu.Lock()
	u.deadline = time.Time{}
	u.mu.Unlock()
	n, err := u.ReadCloser.Read(p)
	u.progress()
	return n, err
}

func (u *upstreamUpload) progress() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.stopped {
		return
	}
	u.deadline = time.Now().Add(u.timeout)
	if u.timer == nil {
		u.timer = time.AfterFunc(u.timeout, u.check)
	}
}

func (u *upstreamUpload) check() {
	u.mu.Lock()
	defer u.mu.Unlock()
	remaining := time.Until(u.deadline)
	switch {
	case u.stopped || u.deadline.IsZero():
		u.timer = nil
	case remaining > 0:
		// Reuse one timer across chunks of a progressing upload.
		u.timer.Reset(remaining)
	default:
		u.stopped = true
		u.cancel(errUploadTimeout)
	}
}

// HTTP/1 may still have a buffered flush pending at WroteRequest. HTTP/2
// allows the response to start before the request finishes. Wait for both.
func (u *upstreamUpload) wroteRequest() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.written = true
	if u.replied {
		u.stopLocked()
	}
}

func (u *upstreamUpload) gotResponse() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.replied = true
	if u.written {
		u.stopLocked()
	}
}

func (u *upstreamUpload) stop() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.stopLocked()
}

func (u *upstreamUpload) stopLocked() {
	u.stopped = true
	if u.timer != nil {
		u.timer.Stop()
	}
}

type cancelOnCloseBody struct {
	io.ReadWriteCloser
	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Close() error { b.cancel(); return b.ReadWriteCloser.Close() }

type upstreamIdleBody struct {
	io.ReadCloser
	timeout    time.Duration
	cancel     context.CancelFunc
	mu         sync.Mutex
	timer      *time.Timer
	expired    bool
	generation uint64
}

func (b *upstreamIdleBody) beginRead() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.generation++
	gen := b.generation
	b.expired = false
	b.timer = time.AfterFunc(b.timeout, func() { b.expire(gen) })
	return gen
}
func (b *upstreamIdleBody) expire(gen uint64) {
	b.mu.Lock()
	if gen != b.generation {
		b.mu.Unlock()
		return
	}
	b.expired = true
	b.mu.Unlock()
	b.cancel()
}
func (b *upstreamIdleBody) Read(p []byte) (int, error) {
	gen := b.beginRead()
	n, err := b.ReadCloser.Read(p)
	b.mu.Lock()
	if gen == b.generation && b.timer != nil {
		b.timer.Stop()
		// Stop may race an already queued callback. Invalidate it before
		// returning, so downstream backpressure cannot expire this read.
		b.generation++
	}
	expired := b.expired
	b.mu.Unlock()
	if expired {
		return 0, upstreamBodyTimeoutError{}
	}
	return n, err
}
func (b *upstreamIdleBody) stop() {
	b.mu.Lock()
	b.generation++
	if b.timer != nil {
		b.timer.Stop()
	}
	b.mu.Unlock()
}
func (b *upstreamIdleBody) Close() error {
	b.stop()
	b.cancel()
	return b.ReadCloser.Close()
}

type upstreamBodyTimeoutError struct{}

func (upstreamBodyTimeoutError) Error() string   { return "upstream response body idle timeout" }
func (upstreamBodyTimeoutError) Timeout() bool   { return true }
func (upstreamBodyTimeoutError) Temporary() bool { return true }
