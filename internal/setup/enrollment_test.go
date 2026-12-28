package setup

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

type localRecoveryRuntime struct{ fakeRuntime }

func (*localRecoveryRuntime) Status(context.Context) Status {
	return Status{AuthURL: "https://example.test/login", AdminRecoveryRequired: true}
}

func TestEnrollmentHelpIsLocal(t *testing.T) {
	s, store, _ := fixture(t)
	s.runtime = &localRecoveryRuntime{}
	session := request(s, "POST", "/api/setup/claim", claimBody(s, "a long test password"), nil).Result().Cookies()[0]
	if err := store.Seal(); err != nil {
		t.Fatal(err)
	}
	check := func(w *httptest.ResponseRecorder, local bool) {
		t.Helper()
		var response struct {
			Tailnet Status `json:"tailnet"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		if response.Tailnet.AdminRecoveryRequired != local || (response.Tailnet.AuthURL != "") != local {
			t.Fatalf("unexpected enrollment hints for local=%v: %+v", local, response.Tailnet)
		}
	}
	const path = "/api/setup/status"
	if w := request(s, "GET", path, "", nil); w.Code != http.StatusUnauthorized {
		t.Fatal("unauthenticated user could read recovery state")
	}
	check(request(s, "GET", path, "", session), true)
	w := httptest.NewRecorder()
	s.Tailnet().ServeHTTP(w, httptest.NewRequest("GET", "https://node.example.ts.net"+path, nil))
	check(w, false)
}
