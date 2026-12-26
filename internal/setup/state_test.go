package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExclusiveState(t *testing.T) {
	dir := t.TempDir()
	lock, err := LockState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if next, err := LockState(dir); err == nil {
		next.Close()
		t.Fatal("concurrent writer admitted")
	}
	lock.Close()
	next, err := LockState(dir)
	if err != nil {
		t.Fatal(err)
	}
	next.Close()
	if err := os.WriteFile(filepath.Join(dir, "routes.json"), []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LockState(dir); err == nil {
		t.Fatal("partial restore treated as fresh")
	}
}
func TestStateRejectsLinks(t *testing.T) {
	target := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(target, []byte("secret"), 0400); err != nil {
		t.Fatal(err)
	}
	for _, link := range []func(string, string) error{os.Symlink, os.Link} {
		dir := t.TempDir()
		if err := link(target, filepath.Join(dir, "settings.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := LockState(dir); err == nil {
			t.Fatal("linked state accepted")
		}
		if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0400 {
			t.Fatal("changed linked target")
		}
	}
}
func TestPrivateClaimToken(t *testing.T) {
	s, store, rt := fixture(t)
	path := filepath.Join(filepath.Dir(store.path), tokenFile)
	for range 2 {
		if err := s.PrepareToken(); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("token mode")
		}
		b, err := os.ReadFile(path)
		if err != nil || strings.TrimSpace(string(b)) != s.SetupToken() {
			t.Fatal("wrong token")
		}
		next := New(store, rt, s.gateway, s.routesPath)
		if next.SetupToken() == s.SetupToken() {
			t.Fatal("reused token")
		}
		s = next
	}
	if err := s.PrepareToken(); err != nil {
		t.Fatal(err)
	}
	if w := request(s, "POST", "/api/setup/claim", claimBody(s, "long test password"), nil); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("retained consumed token")
	}
	if err := s.PrepareToken(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("reissued token after claim")
	}
}
