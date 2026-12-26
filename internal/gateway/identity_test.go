package gateway

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPinnedTransportsDoNotShareConnections(t *testing.T) {
	servers := map[string]string{}
	for _, id := range []string{"device-one", "device-two"} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, id) }))
		defer s.Close()
		servers[id] = s.Listener.Addr().String()
	}
	g := New(nil)
	defer g.CloseIdleConnections()
	g.DialPeer = func(ctx context.Context, id, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, servers[id])
	}
	var routes []Route
	for _, id := range []string{"device-one", "device-two", ""} {
		routes = append(routes, Route{Domain: "app" + id + ".test", Upstream: "http://same-name", PeerID: id, Enabled: true})
	}
	g.Replace(routes)
	for _, route := range routes {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, httptest.NewRequest("GET", "http://"+route.Domain+"/", nil))
		if route.PeerID == "" {
			if w.Code != 404 {
				t.Fatal("unbound legacy route connected", w.Code)
			}
		} else if w.Body.String() != route.PeerID {
			t.Fatal("wrong backend", w.Body.String())
		}
	}
}
