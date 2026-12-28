package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func failStateSync(dir string, afterRename bool) func(*os.File) error {
	return func(f *os.File) error {
		if (f.Name() == dir) == afterRename {
			return &os.PathError{Op: "sync", Path: f.Name(), Err: os.ErrPermission}
		}
		return f.Sync()
	}
}

func storageRequest(h http.Handler, method, path, body string, revision uint64) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "https://gateway.test"+path, strings.NewReader(body))
	req.Header.Set("Origin", "https://gateway.test")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-TS-Egress", "1")
	req.Header.Set("If-Match", strconv.FormatUint(revision, 10))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func checkStorageFailure(t *testing.T, w *httptest.ResponseRecorder, dir string, applied bool) {
	t.Helper()
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), dir) ||
		(w.Header().Get("X-TS-Egress-Applied") == "1") != applied ||
		strings.Contains(w.Body.String(), "may not survive") != applied {
		t.Fatalf("incorrect storage response: %d %s", w.Code, w.Body.String())
	}
}

func checkStorageWarning(t *testing.T, h http.Handler, path string, want bool) {
	t.Helper()
	w := storageRequest(h, "GET", path, "", 0)
	var status struct{ StorageWarning string }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &status) != nil ||
		(status.StorageWarning != "") != want {
		t.Fatalf("%s expected warning=%v, got %q", path, want, status.StorageWarning)
	}
}

func TestRouteSyncFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "routes.json")
	g := New(nil)
	defer g.CloseIdleConnections()
	h := g.Admin(path, "gateway.test", func(context.Context, string) (string, error) { return "admin", nil })
	const host = "app.example.test"
	initial := []Route{{Domain: host, Upstream: "http://backend", PeerID: "p1", Enabled: true}}
	if err := Save(path, initial); err != nil {
		t.Fatal(err)
	}
	g.Replace(initial)
	rev := g.Revision()
	previous := g.live.Load().state[host]
	const change = `[{"domain":"next.example.test","upstream":"http://backend","peerID":"p2","enabled":true}]`
	for _, applied := range []bool{false, true} {
		g.routeWriter.Sync = failStateSync(dir, applied)
		w := storageRequest(h, "PUT", "/api/routes", change, rev)
		checkStorageFailure(t, w, dir, applied)
		got, err := Load(path)
		if err != nil || !slices.Equal(g.Routes(), got) || len(got) != 1 || (got[0].Domain != host) != applied ||
			(g.Revision() != rev) != applied || (previous.ctx.Err() != nil) != applied {
			t.Fatal("live policy, revision, stream cancellation or reopened route disagrees with rename")
		}
		checkStorageWarning(t, h, "/api/status", applied)
	}
	g.routeWriter.Sync = nil
	if w := storageRequest(h, "PUT", "/api/routes", change, rev); w.Code != http.StatusConflict {
		t.Fatal("accepted stale revision after a committed save")
	}
	if w := storageRequest(h, "PUT", "/api/routes", change, g.Revision()); w.Code != http.StatusNoContent {
		t.Fatal(w.Code, w.Body.String())
	}
	checkStorageWarning(t, h, "/api/status", false)
}

func TestBlockSyncFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "blocked-ips.json")
	blocks, err := OpenBlocks(path)
	if err != nil {
		t.Fatal(err)
	}
	g := New(nil)
	g.Blocks = blocks
	h := g.Admin("unused", "gateway.test", func(context.Context, string) (string, error) { return "admin", nil })
	_, rev, _ := blocks.snapshot()
	for _, applied := range []bool{false, true} {
		blocks.writer.Sync = failStateSync(dir, applied)
		w := storageRequest(h, "PUT", "/api/blocks", `{"ip":"192.0.2.7","blocked":true}`, rev)
		checkStorageFailure(t, w, dir, applied)
		disk, err := OpenBlocks(path)
		ips, current, _ := blocks.snapshot()
		if err != nil || !slices.Equal(disk.List(), ips) || blocks.Contains(netip.MustParseAddr("192.0.2.7")) != applied ||
			(current != rev) != applied {
			t.Fatal("live block, revision or reopened state disagrees with rename")
		}
		checkStorageWarning(t, h, "/api/blocks", applied)
	}
	blocks.writer.Sync = nil
	_, current, _ := blocks.snapshot()
	if w := storageRequest(h, "POST", "/api/blocks/retry", "{}", current); w.Code != http.StatusNoContent {
		t.Fatal(w.Code, w.Body.String())
	}
	checkStorageWarning(t, h, "/api/blocks", false)
}

func TestGeoSyncFailure(t *testing.T) {
	for _, optIn := range []bool{true, false} {
		for _, applied := range []bool{false, true} {
			dir := t.TempDir()
			g := New(nil)
			g.Geo = NewGeo(dir)
			t.Cleanup(g.Geo.Close)
			if !optIn {
				if err := g.Geo.SetEnabled(true); err != nil {
					t.Fatal(err)
				}
			}
			h := g.Admin("unused", "gateway.test", func(context.Context, string) (string, error) { return "admin", nil })
			body := `{"enabled":` + strconv.FormatBool(optIn) + "}"
			g.Geo.writer.Sync = failStateSync(dir, applied)
			w := storageRequest(h, "PUT", "/api/geolocation", body, 0)
			checkStorageFailure(t, w, dir, applied)
			disk := NewGeo(dir)
			t.Cleanup(disk.Close)
			// Opt-out stops disclosure even when the previous file is untouched.
			if disk.Enabled() != (optIn == applied) || g.Geo.Enabled() != (optIn && applied) {
				t.Fatalf("unexpected preference: opt-in=%v applied=%v live=%v file=%v", optIn, applied, g.Geo.Enabled(), disk.Enabled())
			}
			w = storageRequest(h, "GET", "/api/geolocation", "", 0)
			var status struct{ Enabled, Persisted bool }
			if json.Unmarshal(w.Body.Bytes(), &status) != nil || status.Enabled != g.Geo.Enabled() || status.Persisted != (optIn && !applied) {
				t.Fatalf("unexpected preference status: %s", w.Body.String())
			}
			g.Geo.writer.Sync = nil
			w = storageRequest(h, "PUT", "/api/geolocation", body, 0)
			reopened := NewGeo(dir)
			t.Cleanup(reopened.Close)
			if enabled, persisted := g.Geo.preference(); w.Code != http.StatusNoContent || enabled != optIn || !persisted || reopened.Enabled() != optIn {
				t.Fatal("could not retry country lookup preference")
			}
		}
	}
}
