package setup

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// Revoke the session between the first authorization check and the final
// JSON read. Waiting for EOF here avoids any dependence on scheduler timing.
type beforeEOF func()

func (f beforeEOF) Read([]byte) (int, error) {
	f()
	return 0, io.EOF
}

func TestRevocationDuringLocalMutation(t *testing.T) {
	for _, action := range []string{"logout", "login"} {
		for _, change := range []struct{ method, path, body string }{
			{"PUT", "/api/setup/settings", `{"hostname":"changed","connect":true}`},
			{"POST", "/api/setup/password", `{"current":"original password","next":"replacement password"}`},
		} {
			t.Run(action+change.path, func(t *testing.T) {
				s, store, rt := fixture(t)
				session := request(s, "POST", "/api/setup/claim", claimBody(s, "original password"), nil).Result().Cookies()[0]
				revision := store.Revision()
				var replacement *http.Cookie
				revoke := func() {
					resetRate(s)
					w := request(s, "POST", "/api/setup/"+action, `{"password":"original password"}`, session)
					if w.Code != http.StatusNoContent {
						t.Fatalf("%s failed: %d %s", action, w.Code, w.Body.String())
					}
					if action == "login" {
						replacement = w.Result().Cookies()[0]
					}
				}
				body := io.MultiReader(strings.NewReader(change.body), beforeEOF(revoke))
				r := httptest.NewRequest(change.method, "http://localhost:8080"+change.path, body)
				r.Header.Set("Origin", "http://localhost:8080")
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("X-TS-Egress", "1")
				r.Header.Set("If-Match", strconv.FormatUint(revision, 10))
				r.AddCookie(session)
				w := httptest.NewRecorder()
				s.ServeHTTP(w, r)
				if w.Code != http.StatusUnauthorized || store.Revision() != revision || rt.connections != 0 {
					t.Fatalf("revoked request returned %d, revision %d, connections %d", w.Code, store.Revision(), rt.connections)
				}
				if replacement != nil {
					stale := request(s, "POST", "/api/setup/logout", "{}", session)
					if stale.Code != http.StatusUnauthorized || len(stale.Result().Cookies()) != 0 {
						t.Fatal("stale logout changed the session cookie")
					}
					if request(s, "GET", "/api/setup/status", "", replacement).Code != http.StatusOK {
						t.Fatal("new session was revoked")
					}
				}
			})
		}
	}
}

type logoutDuringStatus struct {
	fakeRuntime
	logout func()
}

func (rt *logoutDuringStatus) Reauthenticate(context.Context) error { return nil }
func (rt *logoutDuringStatus) Status(context.Context) Status {
	rt.logout()
	return Status{AuthURL: "https://example.test/private-link"}
}

func TestLogoutWhileWaitingForAuthURL(t *testing.T) {
	for _, method := range []string{"GET", "POST"} {
		t.Run(method, func(t *testing.T) {
			s, store, _ := fixture(t)
			session := request(s, "POST", "/api/setup/claim", claimBody(s, "original password"), nil).Result().Cookies()[0]
			settings := store.Get()
			settings.Connect = true
			if err := store.Update(settings); err != nil {
				t.Fatal(err)
			}
			s.runtime = &logoutDuringStatus{logout: func() {
				if request(s, "POST", "/api/setup/logout", "{}", session).Code != http.StatusNoContent {
					t.Fatal("logout failed")
				}
			}}
			path := "/api/setup/status"
			if method == "POST" {
				path = "/api/setup/reauthenticate"
			}
			w := request(s, method, path, "{}", session)
			if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "private-link") {
				t.Fatal("returned a sign-in URL after logout", w.Code)
			}
		})
	}
}
