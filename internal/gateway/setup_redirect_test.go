package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPrivateSetupBookmarkUsesDashboard(t *testing.T) {
	g := New(nil)
	defer g.CloseIdleConnections()
	const host = "gateway.example.ts.net"
	for _, authorized := range []bool{true, false} {
		h := g.AdminWithSetup("", host, "https://"+host, func(context.Context, string) (string, error) {
			if !authorized {
				return "", errors.New("denied")
			}
			return "owner@example.test", nil
		}, http.NotFoundHandler())
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "https://"+host+"/setup?step=3", nil))
		if authorized {
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/dashboard" {
				t.Fatal(w.Code, w.Header().Get("Location"))
			}
		} else if w.Code != http.StatusForbidden {
			t.Fatal(w.Code)
		}
	}
}
