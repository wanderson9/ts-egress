package gateway

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestBlocksPersistAndRejectPublicRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blocked-ips.json")
	b, err := OpenBlocks(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = b.Set("::ffff:8.8.8.8", true); err != nil {
		t.Fatal(err)
	}
	b, err = OpenBlocks(path)
	if err != nil {
		t.Fatal(err)
	}
	if !b.Contains(netip.MustParseAddr("8.8.8.8")) {
		t.Fatal("block not persisted/canonicalized")
	}
	g := New((&net.Dialer{}).DialContext)
	g.Blocks = b
	g.Replace([]Route{{Domain: "app.example.com", Upstream: "http://server:3000", Enabled: true}})
	r := httptest.NewRequest("GET", "http://app.example.com/", nil)
	r.RemoteAddr = "8.8.8.8:1234"
	r.Header.Set("X-Forwarded-For", "1.1.1.1")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || g.Requests.Load() != 0 {
		t.Fatal("blocked request reached proxy", w.Code)
	}
	if err = b.Set("8.8.8.8", false); err != nil {
		t.Fatal(err)
	}
	b, err = OpenBlocks(path)
	if err != nil || b.Contains(netip.MustParseAddr("8.8.8.8")) {
		t.Fatal("unblock not persisted", err)
	}
}

func TestBlockAPIRequiresIdentityAndOrigin(t *testing.T) {
	g := New((&net.Dialer{}).DialContext)
	var err error
	g.Blocks, err = OpenBlocks(filepath.Join(t.TempDir(), "blocked-ips.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		actor, origin string
		code          int
	}{{"", "https://egress.ts.net", 403}, {"admin", "https://evil.example", 403}, {"admin", "https://egress.ts.net", 204}} {
		h := g.Admin("unused", "egress.ts.net", func(context.Context, string) (string, error) { return tc.actor, nil })
		r := httptest.NewRequest("PUT", "https://egress.ts.net/api/blocks", strings.NewReader(`{"ip":"8.8.8.8","blocked":true}`))
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("If-Match", strconv.FormatUint(g.Blocks.revision, 10))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-TS-Egress", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	g.Blocks.path = filepath.Join(t.TempDir(), "missing", "blocks.json")
	if err := g.Blocks.Set("1.1.1.1", true); err == nil || g.Blocks.Contains(netip.MustParseAddr("1.1.1.1")) {
		t.Fatal("failed write applied block")
	}
}

func TestBlockAPIStatusCodes(t *testing.T) {
	g := New((&net.Dialer{}).DialContext)
	var err error
	g.Blocks, err = OpenBlocks(filepath.Join(t.TempDir(), "blocked-ips.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := g.Admin("unused", "egress.ts.net", func(context.Context, string) (string, error) { return "admin", nil })
	send := func(ip string) int {
		r := httptest.NewRequest("PUT", "https://egress.ts.net/api/blocks", strings.NewReader(`{"ip":"`+ip+`","blocked":true}`))
		r.Header.Set("Origin", "https://egress.ts.net")
		r.Header.Set("If-Match", strconv.FormatUint(g.Blocks.revision, 10))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-TS-Egress", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for _, bad := range []string{"not-an-ip", "0.0.0.0/0"} {
		if code := send(bad); code != http.StatusBadRequest {
			t.Fatalf("%q: got status %d, want 400", bad, code)
		}
	}
	g.Blocks.path = filepath.Join(t.TempDir(), "missing", "blocks.json")
	if code := send("1.1.1.1"); code != http.StatusInternalServerError {
		t.Fatalf("persistence failure: got status %d, want 500", code)
	}
}

func TestSettingsPageRequiresIdentity(t *testing.T) {
	g := New((&net.Dialer{}).DialContext)
	for _, actor := range []string{"", "admin"} {
		h := g.Admin("unused", "egress.ts.net", func(context.Context, string) (string, error) { return actor, nil })
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "https://egress.ts.net/settings", nil))
		if actor == "" && w.Code != 403 {
			t.Fatal(w.Code)
		}
		if actor != "" && (w.Code != 200 || !strings.Contains(w.Body.String(), `data-page="settings"`)) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}

func TestClientRankingUsesCombinedTraffic(t *testing.T) {
	var a Activity
	a.record("app.example.com", netip.MustParseAddr("1.1.1.1"), Totals{Requests: 100, Received: 10, Sent: 10})
	a.record("app.example.com", netip.MustParseAddr("8.8.8.8"), Totals{Requests: 1, Received: 100, Sent: 1000})
	s := a.Snapshot("app.example.com")
	if len(s.Clients) != 2 || s.Clients[0].IP != "8.8.8.8" {
		t.Fatalf("clients not traffic ranked: %+v", s.Clients)
	}
}

func TestActivityDistinguishesIndividualAndRangeBlocks(t *testing.T) {
	b, err := OpenBlocks(filepath.Join(t.TempDir(), "blocks.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"192.0.2.8", "192.0.2.0/24", "192.0.2.0/25", "203.0.113.33"} {
		if err := b.Set(v, true); err != nil {
			t.Fatal(err)
		}
	}
	clients := []ClientActivity{{IP: "192.0.2.8"}, {IP: "192.0.2.190"}, {IP: "Other / limited"}}
	ips, ranges, _, _ := b.activityBlocks(clients)
	if len(ips) != 1 || ips[0] != "192.0.2.8" || len(ranges) != 2 || ranges[ips[0]] != "192.0.2.0/25" || ranges["192.0.2.190"] != "192.0.2.0/24" {
		t.Fatal(ips, ranges)
	}
}

func TestBlockReviewUsesCanonicalNetworkAndRevision(t *testing.T) {
	g := New(nil)
	defer g.CloseIdleConnections()
	var err error
	g.Blocks, err = OpenBlocks(filepath.Join(t.TempDir(), "blocks.json"))
	if err != nil {
		t.Fatal(err)
	}
	g.Replace([]Route{{Domain: "app.example.com", Upstream: "http://backend", Enabled: true}})
	g.Activity.record("app.example.com", netip.MustParseAddr("192.0.2.9"), Totals{Requests: 1})
	h := g.Admin("unused", "egress.ts.net", func(context.Context, string) (string, error) { return "admin", nil })
	call := func(method, endpoint, body, revision string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://egress.ts.net/api/"+endpoint, strings.NewReader(body))
		r.Header.Set("Origin", "https://egress.ts.net")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-TS-Egress", "1")
		if revision != "" {
			r.Header.Set("If-Match", revision)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d, %s", method, endpoint, w.Code, want, w.Body.String())
		}
		return w
	}
	tag := func() string { return call("GET", "blocks", "", "", 200).Header().Get("ETag") }
	before := tag()
	if before == "" {
		t.Fatal("block list missing ETag")
	}
	for input, want := range map[string]string{"192.0.2.9/24": "192.0.2.0/24", "2001:db8:1:2::42/64": "2001:db8:1:2::/64", "::ffff:192.0.2.9": "192.0.2.9", "192.0.2.9/32": "192.0.2.9"} {
		got := call("POST", "blocks/preview", `{"ip":"`+input+`"}`, "", 200)
		if strings.TrimSpace(got.Body.String()) != `{"ip":"`+want+`"}` {
			t.Fatalf("preview %q: %s", input, got.Body.String())
		}
	}
	call("POST", "blocks/preview", `{"ip":"::/0"}`, "", 400)
	call("PUT", "blocks", `{"ip":"192.0.2.9/24","blocked":true}`, before, 400)
	const block = `{"ip":"192.0.2.0/24","blocked":true}`
	const unblock = `{"ip":"192.0.2.0/24","blocked":false}`
	call("PUT", "blocks", block, "", 428)
	call("PUT", "blocks", block, "*", 428)
	if tag() != before || len(g.Blocks.List()) != 0 {
		t.Fatal("preview or invalid request changed blocks")
	}
	call("PUT", "blocks", block, before, 204)
	after := tag()
	if after == before {
		t.Fatal("revision did not advance")
	}
	call("PUT", "blocks", unblock, before, 409)
	call("PUT", "blocks", `{"ip":"192.0.2.9","blocked":true}`, before, 409)
	activity := call("GET", "activity?domain=app.example.com", "", "", 200).Body.String()
	if !strings.Contains(activity, `"blocksRevision":`+strings.Trim(after, `"`)) || !strings.Contains(activity, `"192.0.2.9":"192.0.2.0/24"`) {
		t.Fatalf("inconsistent activity: %s", activity)
	}
	call("PUT", "blocks", unblock, after, 204)
	call("PUT", "blocks", block, after, 409)
	if len(g.Blocks.List()) != 0 {
		t.Fatal("stale block applied")
	}
}
