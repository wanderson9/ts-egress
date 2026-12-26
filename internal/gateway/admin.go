package gateway

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"ts-egress/internal/ui"
)

type Identity func(context.Context, string) (string, error)
type adminAccess struct{ actor string }
type adminAccessKey struct{}

// AdminIdentity is set only by the verified tailnet authorization wrapper.
func AdminIdentity(ctx context.Context) string {
	a, _ := ctx.Value(adminAccessKey{}).(adminAccess)
	return a.actor
}

func (g *Gateway) Admin(path, host string, identify Identity) http.Handler {
	return g.AdminOrigin(path, host, "https://"+host, identify)
}

// AdminOrigin also supports the authenticated loopback recovery console.
func (g *Gateway) AdminOrigin(path, host, origin string, identify Identity) http.Handler {
	return g.AdminWithSetup(path, host, origin, identify, nil)
}
func (g *Gateway) AdminWithSetup(path, host, origin string, identify Identity, settings http.Handler) http.Handler {
	return g.AdminWithHost(path, func() (string, string) { return host, origin }, identify, settings)
}
func (g *Gateway) AdminWithHost(path string, target func() (host, origin string), identify Identity, settings http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/version", ui.VersionInfo)
	mux.HandleFunc("GET /settings", func(w http.ResponseWriter, r *http.Request) { ui.Serve(w, r, "settings") })
	configurationAdmin := func(r *http.Request) bool {
		access, ok := r.Context().Value(adminAccessKey{}).(adminAccess)
		return ok && access.actor != ""
	}
	if settings != nil {
		wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/setup/settings" {
				if !configurationAdmin(r) {
					http.Error(w, "local administrator credentials required", http.StatusForbidden)
					return
				}
			} else if !privateIdentityRequest(r) && r.URL.Path != "/api/setup/password" {
				http.Error(w, "not authorized", http.StatusForbidden)
				return
			}
			settings.ServeHTTP(w, r)
		})
		mux.Handle("GET /api/setup/", wrapped)
		mux.Handle("POST /api/setup/", wrapped)
		mux.Handle("OPTIONS /api/setup/", wrapped)
		mux.Handle("PATCH /api/setup/", wrapped)
		mux.Handle("PUT /api/setup/", wrapped)
		mux.Handle("GET /setup", wrapped)
		mux.Handle("POST /api/setup/password", wrapped)
	}
	validMutation := func(r *http.Request) bool {
		origin, _ := r.Context().Value(adminOriginKey{}).(string)
		if origin == "" || r.Header.Get("Origin") != origin || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-TS-Egress") != "1" {
			return false
		}
		access, ok := r.Context().Value(adminAccessKey{}).(adminAccess)
		return ok && access.actor != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Origin")), []byte(origin)) == 1
	}
	mux.HandleFunc("GET /api/blocks", func(w http.ResponseWriter, r *http.Request) {
		if g.Blocks == nil {
			http.Error(w, "IP blocking unavailable", 503)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"ips": g.Blocks.List()})
	})
	mux.HandleFunc("PUT /api/blocks", func(w http.ResponseWriter, r *http.Request) {
		if !validMutation(r) {
			http.Error(w, "invalid request origin", 403)
			return
		}
		if g.Blocks == nil {
			http.Error(w, "IP blocking unavailable", 503)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		var body struct {
			IP      string `json:"ip"`
			Blocked *bool  `json:"blocked"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || body.Blocked == nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid JSON", 400)
			return
		}
		if err := g.Blocks.Set(body.IP, *body.Blocked); err != nil {
			if errors.Is(err, ErrInvalidBlock) {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			http.Error(w, "could not save IP block: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		routes, revision := g.Configuration()
		for i := range routes {
			routes[i].BasicAuthPassword = ""
			routes[i].BasicAuth = routes[i].BasicAuthUser != ""
		}
		health := map[string]ServiceHealth{}
		if g.Health != nil {
			health = g.Health.Snapshot(routes)
		}
		connection := map[string]any{}
		if g.Connection != nil {
			connection = g.Connection(r.Context())
		}
		w.Header().Set("ETag", `"`+strconv.FormatUint(revision, 10)+`"`)
		json.NewEncoder(w).Encode(map[string]any{"routes": routes, "revision": revision, "requests": g.Requests.Load(), "failures": g.Failures.Load(), "sites": g.Activity.Summaries(), "health": health, "connection": connection})
	})
	mux.HandleFunc("POST /api/certificate/retry", func(w http.ResponseWriter, r *http.Request) {
		if !validMutation(r) {
			http.Error(w, "invalid request origin", 403)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		var body struct {
			Domain string `json:"domain"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid JSON", 400)
			return
		}
		if g.Allows(r.Context(), body.Domain) != nil {
			http.Error(w, "service must be enabled", 400)
			return
		}
		if g.Health == nil || g.RetryCertificate == nil {
			http.Error(w, "certificate retry unavailable", 503)
			return
		}
		if !g.Health.RetryContext(g.RetryContext, body.Domain, g.RetryCertificate) {
			http.Error(w, "retry unavailable; wait one minute after the previous attempt", 409)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("GET /api/activity", func(w http.ResponseWriter, r *http.Request) {
		domain := r.URL.Query().Get("domain")
		found := false
		for _, route := range g.Routes() {
			if route.Domain == domain {
				found = true
				break
			}
		}
		if !found {
			http.NotFound(w, r)
			return
		}
		activity := g.Activity.Snapshot(domain)
		countries := map[string]Country{}
		if g.Geo != nil && g.Geo.Enabled() && r.URL.Query().Get("geolocation") == "enabled" {
			countries = g.Geo.Countries(activity.Clients)
		}
		blocked, ranges := g.Blocks.activityBlocks(activity.Clients)
		json.NewEncoder(w).Encode(map[string]any{"activity": activity, "countries": countries, "blockedIPs": blocked, "blockedRanges": ranges, "blockingAvailable": g.Blocks != nil})
	})
	mux.HandleFunc("GET /api/geolocation", func(w http.ResponseWriter, r *http.Request) {
		if !privateIdentityRequest(r) {
			http.Error(w, "tailnet identity required", http.StatusForbidden)
			return
		}
		if g.Geo == nil {
			http.Error(w, "geolocation unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"enabled": g.Geo.Enabled()})
	})
	mux.HandleFunc("PUT /api/geolocation", func(w http.ResponseWriter, r *http.Request) {
		if !privateIdentityRequest(r) {
			http.Error(w, "tailnet identity required", http.StatusForbidden)
			return
		}
		if !validMutation(r) {
			http.Error(w, "invalid request origin or content type", http.StatusForbidden)
			return
		}
		if g.Geo == nil {
			http.Error(w, "geolocation unavailable", http.StatusServiceUnavailable)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		var body struct {
			Enabled *bool `json:"enabled"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || body.Enabled == nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if err := g.Geo.SetEnabled(*body.Enabled); err != nil {
			http.Error(w, "could not persist geolocation preference", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PUT /api/routes", func(w http.ResponseWriter, r *http.Request) {
		if !validMutation(r) {
			http.Error(w, "invalid request origin or content type", 403)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 256*1024)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		var routes []Route
		if err := dec.Decode(&routes); err != nil || routes == nil {
			http.Error(w, "invalid route JSON", 400)
			return
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			http.Error(w, "unexpected trailing data", 400)
			return
		}
		for i := range routes {
			if routes[i].BasicAuthUser == "" {
				continue
			}
			if strings.HasPrefix(routes[i].BasicAuthPassword, "bcrypt:") {
				http.Error(w, "password verifier is not accepted from clients", 400)
				return
			}
			// Blank keeps the stored verifier and is checked after the merge below.
			if password := routes[i].BasicAuthPassword; password != "" && len(password) < MinBasicAuthPassword {
				http.Error(w, "basic authentication password must be at least "+strconv.Itoa(MinBasicAuthPassword)+" bytes", 400)
				return
			}
		}
		revision, err := strconv.ParseUint(r.Header.Get("If-Match"), 10, 64)
		if err != nil {
			http.Error(w, "route configuration changed; reload before saving", http.StatusConflict)
			return
		}
		g.configMu.Lock()
		defer g.configMu.Unlock()
		if revision != g.Revision() {
			http.Error(w, "route configuration changed; reload before saving", http.StatusConflict)
			return
		}
		if revision == ^uint64(0) {
			http.Error(w, "route revision exhausted", http.StatusConflict)
			return
		}
		// Merge only from the same snapshot that the revision protects.
		oldRoutes := g.Routes()
		legacy := map[string]string{}
		for _, old := range oldRoutes {
			if old.Enabled && old.PeerID == "" {
				legacy[old.Domain] = old.Upstream
			}
		}
		for i := range routes {
			if g.DialPeer != nil && routes[i].Enabled && routes[i].PeerID == "" && legacy[routes[i].Domain] != routes[i].Upstream {
				http.Error(w, "edit "+routes[i].Domain+" and select its Tailscale device before enabling it", 400)
				return
			}
			if routes[i].BasicAuthUser != "" && routes[i].BasicAuthPassword == "" {
				for _, old := range oldRoutes {
					if old.Domain == routes[i].Domain && old.BasicAuthUser != "" && old.BasicAuthUser == routes[i].BasicAuthUser {
						routes[i].BasicAuthPassword = old.BasicAuthPassword
						break
					}
				}
			}
		}
		for _, old := range oldRoutes {
			if old.BasicAuthUser == "" || r.Header.Get("X-Confirm-Auth-Removal") == "1" {
				continue
			}
			authPreserved := false
			for _, next := range routes {
				if next.Domain == old.Domain && next.BasicAuthUser != "" {
					authPreserved = true
					break
				}
			}
			if !authPreserved {
				http.Error(w, "confirm removal of site authentication", 409)
				return
			}
		}
		if err := Validate(routes); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		storedRoutes, err := PersistedRoutes(routes)
		if err != nil {
			http.Error(w, "could not secure route credentials", 500)
			return
		}
		if err := Save(path, storedRoutes); err != nil {
			slog.Error("save routes", "error", err)
			http.Error(w, "could not persist routes", 500)
			return
		}
		g.replace(storedRoutes)
		slog.Info("routes updated", "actor", r.Context().Value(actorKey{}), "count", len(routes))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		ui.Serve(w, r, "dashboard")
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, origin := target()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if len(origin) >= 8 && origin[:8] == "https://" {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		ui.SetSecurityPolicy(w)
		if host == "" || r.Host != host {
			http.Error(w, "invalid host", 403)
			return
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		who, err := identify(r.Context(), r.RemoteAddr)
		if err != nil || who == "" {
			http.Error(w, "not authorized", 403)
			return
		}
		access := adminAccess{actor: who}
		ctx := context.WithValue(context.WithValue(context.WithValue(r.Context(), actorKey{}, who), adminAccessKey{}, access), adminOriginKey{}, origin)
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions && r.Header.Get("Origin") != origin {
			http.Error(w, "invalid request origin", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func privateIdentityRequest(r *http.Request) bool {
	a, ok := r.Context().Value(adminAccessKey{}).(adminAccess)
	return ok && a.actor != ""
}

func hasDomain(routes []Route, domain string) bool {
	for _, route := range routes {
		if route.Domain == domain {
			return true
		}
	}
	return false
}

type actorKey struct{}
type adminOriginKey struct{}
