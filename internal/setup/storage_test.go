package setup

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Fail the temp file sync before rename or the directory sync after rename.
// Production still performs both writes and the real atomic replacement.
func failSettingsSync(s *Store, afterRename bool) {
	s.writer.Sync = func(f *os.File) error {
		if (f.Name() == filepath.Dir(s.path)) == afterRename {
			return &os.PathError{Op: "sync", Path: f.Name(), Err: os.ErrPermission}
		}
		return f.Sync()
	}
}

func checkSettingsFailure(t *testing.T, w *httptest.ResponseRecorder, s *Store, applied bool) {
	t.Helper()
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), filepath.Dir(s.path)) ||
		(w.Header().Get("X-TS-Egress-Applied") == "1") != applied ||
		strings.Contains(w.Body.String(), "may not survive") != applied {
		t.Fatalf("incorrect storage failure response: %d %s", w.Code, w.Body.String())
	}
	onDisk, err := Open(filepath.Dir(s.path))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.Get(), onDisk.Get()) {
		t.Fatal("reopened settings do not match running policy")
	}
}

func TestSettingsSyncFailure(t *testing.T) {
	s, store, rt := fixture(t)
	cookie := request(s, "POST", "/api/setup/claim", claimBody(s, "original password"), nil).Result().Cookies()[0]
	initial := store.Get()
	initial.Admins = []string{"owner@example.test", "other@example.test"}
	if err := store.Update(initial); err != nil {
		t.Fatal(err)
	}
	if err := store.AuthorizeAdmin("owner@example.test", 1); err != nil {
		t.Fatal(err)
	}
	if err := store.AuthorizeAdmin("other@example.test", 2); err != nil {
		t.Fatal(err)
	}
	revision := store.Revision()
	const body = `{"hostname":"egress","admins":["owner@example.test"],"connect":true}`
	for _, applied := range []bool{false, true} {
		failSettingsSync(store, applied)
		w := request(s, "PUT", "/api/setup/settings", body, cookie)
		checkSettingsFailure(t, w, store, applied)
		live, rev := store.Snapshot()
		if live.adminIDs["owner@example.test"] != 1 || (rev != revision) != applied || live.Admits("other@example.test") == applied ||
			(live.adminIDs["other@example.test"] != 0) == applied || (rt.connections != 0) != applied {
			t.Fatal("live administrator policy, revision or connection state disagrees with commit outcome")
		}
	}
	checkWarning := func(want bool) {
		t.Helper()
		w := request(s, "GET", "/api/setup/status", "", cookie)
		var status struct{ StorageWarning string }
		if json.Unmarshal(w.Body.Bytes(), &status) != nil || (status.StorageWarning != "") != want {
			t.Fatalf("expected warning=%v, got %q", want, status.StorageWarning)
		}
	}
	checkWarning(true)
	store.writer.Sync = nil
	if w := request(s, "PUT", "/api/setup/settings", body, cookie); w.Code != http.StatusNoContent {
		t.Fatal(w.Code, w.Body.String())
	}
	checkWarning(false)
}

func TestClaimAndPasswordSyncFailure(t *testing.T) {
	s, store, _ := fixture(t)
	if err := s.PrepareToken(); err != nil {
		t.Fatal(err)
	}
	for _, applied := range []bool{false, true} {
		failSettingsSync(store, applied)
		resetRate(s)
		w := request(s, "POST", "/api/setup/claim", claimBody(s, "original password"), nil)
		checkSettingsFailure(t, w, store, applied)
		_, err := os.Stat(filepath.Join(filepath.Dir(store.path), tokenFile))
		if errors.Is(err, os.ErrNotExist) != applied || (store.Get().PasswordHash != "") != applied ||
			len(w.Result().Cookies()) != 0 {
			t.Fatal("setup token, claim or session state disagrees with commit outcome")
		}
	}
	resetRate(s)
	login := request(s, "POST", "/api/setup/login", `{"password":"original password"}`, nil)
	if login.Code != http.StatusNoContent {
		t.Fatal(login.Code, login.Body.String())
	}
	cookie := login.Result().Cookies()[0]
	for _, applied := range []bool{false, true} {
		failSettingsSync(store, applied)
		s.nextPasswordChange = time.Time{}
		w := request(s, "POST", "/api/setup/password", `{"current":"original password","next":"replacement password"}`, cookie)
		checkSettingsFailure(t, w, store, applied)
		status := request(s, "GET", "/api/setup/status", "", cookie)
		if (status.Code == http.StatusUnauthorized) != applied || (len(w.Result().Cookies()) != 0) != applied {
			t.Fatal("password change did not revoke the session at commit")
		}
	}
	resetRate(s)
	if w := request(s, "POST", "/api/setup/login", `{"password":"replacement password"}`, nil); w.Code != http.StatusNoContent {
		t.Fatal(w.Code, w.Body.String())
	}
}
