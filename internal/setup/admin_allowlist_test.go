package setup

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestEmptyAllowlistNeedsConfirmationOnlyWhenRemovingRestriction(t *testing.T) {
	if !requiresAdminConfirmation([]string{"admin@example.com"}, nil, "") {
		t.Fatal("restricted-to-empty transition must be confirmed")
	}
	if requiresAdminConfirmation(nil, nil, "") {
		t.Fatal("initial empty-list setup must remain savable")
	}
	if !requiresAdminConfirmation([]string{"admin@example.com"}, []string{"other@example.com"}, "admin@example.com") {
		t.Fatal("self-removal must remain confirmed")
	}
}

func TestTailnetOpenAdminAccessRequiresDedicatedConfirmation(t *testing.T) {
	s, store, _ := fixture(t)
	if err := store.Claim("a long test password"); err != nil {
		t.Fatal(err)
	}
	v := store.Get()
	v.Admins = []string{"me@example.com"}
	if err := store.Update(v); err != nil {
		t.Fatal(err)
	}
	host := "egress.tail.ts.net"
	h := testGateway().AdminWithSetup("unused", host, "https://"+host, func(context.Context, string) (string, error) { return "me@example.com", nil }, s.Tailnet())
	v = store.Get()
	v.Admins = nil
	v.OpenAccess = true
	body, _ := json.Marshal(v)
	revision := store.Revision()
	for _, header := range []string{"", "X-Confirm-Admin-Lockout", "X-Confirm-Admin-Change"} {
		r := httptest.NewRequest("PUT", "https://"+host+"/api/setup/settings", strings.NewReader(string(body)))
		r.Header.Set("Origin", "https://"+host)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-TS-Egress", "1")
		r.Header.Set("If-Match", strconv.FormatUint(revision, 10))
		if header != "" {
			r.Header.Set(header, "1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if header != "X-Confirm-Admin-Change" {
			if w.Code != http.StatusConflict || store.Revision() != revision {
				t.Fatalf("unconfirmed access broadening: %d %s", w.Code, w.Body.String())
			}
		} else if w.Code != http.StatusNoContent {
			t.Fatalf("confirmed save: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestAdminIDBindingAndRecovery(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Claim("initial test password"); err != nil {
		t.Fatal(err)
	}
	const login = "admin@example.com"
	if ok, err := s.AdoptOwner(login, 42); !ok || err != nil {
		t.Fatal(err)
	}
	if err := s.AuthorizeAdmin(login, 43); err == nil {
		t.Fatal("replacement inherited owner login")
	}
	v := s.Get()
	v.Admins = append(v.Admins, "other@example.com")
	if err := s.Update(v); err != nil {
		t.Fatal(err)
	}
	if err := s.AuthorizeAdmin("other@example.com", 7); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.AuthorizeAdmin("other@example.com", 8) == nil || s.AuthorizeAdmin(login, 43) == nil {
		t.Fatal("binding lost")
	}
	if err := s.RecoverAdmin("replacement password", nil); err != nil {
		t.Fatal(err)
	}
	if s.AuthorizeAdmin(login, 43) == nil {
		t.Fatal("password reset changed admin identity")
	}
	if err := s.RecoverAdmin("replacement password", []string{login}); err != nil {
		t.Fatal(err)
	}
	if s.AuthorizeAdmin(login, 43) != nil || s.AuthorizeAdmin("other@example.com", 7) == nil {
		t.Fatal("offline recovery did not replace bindings")
	}
}

func TestLocalSetupRequiresOpenAccessConfirmation(t *testing.T) {
	s, store, _ := fixture(t)
	cookie := request(s, "POST", "/api/setup/claim", claimBody(s, "long test password"), nil).Result().Cookies()[0]
	body := `{"hostname":"gateway","admins":[],"openAccess":true}`
	if w := request(s, "PUT", "/api/setup/settings", body, cookie); w.Code != 409 || store.Get().OpenAccess {
		t.Fatal("unconfirmed open access", w.Code)
	}
}
