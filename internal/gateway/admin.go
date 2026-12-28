package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"ts-egress/internal/statefile"
	"ts-egress/internal/ui"
)

type Identity func(context.Context, string) (string, error)
type adminAccessKey struct{}
type routeReviewKey struct{}

var ErrReviewRoutes = errors.New("review the current services before changing public HTTPS")

// WithConfirmedPublicHTTPS keeps the reviewed route set stable during a settings
// commit. Only hold configMu after decoding and validating the request.
func WithConfirmedPublicHTTPS(r *http.Request, apply func() error) error {
	g, _ := r.Context().Value(routeReviewKey{}).(*Gateway)
	revision, err := strconv.ParseUint(r.Header.Get("X-Confirm-Public-HTTPS-Revision"), 10, 64)
	if g == nil || err != nil {
		return ErrReviewRoutes
	}
	g.configMu.Lock()
	defer g.configMu.Unlock()
	if revision != g.Revision() {
		return ErrReviewRoutes
	}
	return apply()
}

// AdminIdentity is set only by the verified tailnet authorization wrapper.
func AdminIdentity(ctx context.Context) string {
	actor, _ := ctx.Value(adminAccessKey{}).(string)
	return actor
}

func (g *Gateway) Admin(path, host string, identify Identity) http.Handler {
	return g.AdminWithSetup(path, host, "https://"+host, identify, nil)
}

func (g *Gateway) AdminWithSetup(path, host, origin string, identify Identity, settings http.Handler) http.Handler {
	return g.AdminWithHost(path, func() (string, string) { return host, origin }, identify, settings)
}
func (g *Gateway) AdminWithHost(path string, target func() (host, origin string), identify Identity, settings http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/version", ui.VersionInfo)
	mux.HandleFunc("GET /settings", func(w http.ResponseWriter, r *http.Request) { ui.Serve(w, r, "settings") })
	if settings != nil {
		mux.Handle("GET /api/setup/", settings)
		mux.Handle("POST /api/setup/", settings)
		mux.HandleFunc("PUT /api/setup/", func(w http.ResponseWriter, r *http.Request) {
			settings.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), routeReviewKey{}, g)))
		})
	}
	// Old bookmarks must use the same service editor and access review.
	mux.Handle("GET /setup", http.RedirectHandler("/dashboard", http.StatusSeeOther))
	mux.HandleFunc("GET /api/blocks", g.handleBlocks)
	mux.HandleFunc("POST /api/blocks/preview", g.handleBlocks)
	mux.HandleFunc("POST /api/blocks/retry", g.handleBlocks)
	mux.HandleFunc("PUT /api/blocks", g.handleBlocks)
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		g.configMu.Lock()
		routes, revision := g.Configuration()
		warning := ui.StorageWarning("Service changes", g.routeWriter.Uncertain())
		g.configMu.Unlock()
		for i := range routes {
			routes[i].BasicAuthPassword = ""
			routes[i].BasicAuth = routes[i].BasicAuthUser != ""
		}
		connection := map[string]any{}
		if g.Connection != nil {
			connection = g.Connection(r.Context())
		}
		health := map[string]ServiceHealth{}
		if g.Health != nil {
			health = g.Health.Snapshot(routes)
		}
		w.Header().Set("ETag", `"`+strconv.FormatUint(revision, 10)+`"`)
		json.NewEncoder(w).Encode(map[string]any{"routes": routes, "revision": revision, "requests": g.Requests.Load(), "failures": g.Failures.Load(), "sites": g.Activity.Summaries(), "health": health, "connection": connection, "storageWarning": warning})
	})
	mux.HandleFunc("POST /api/certificate/retry", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		var body struct {
			Domain string `json:"domain"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if g.Allows(r.Context(), body.Domain) != nil {
			http.Error(w, "service must be enabled", http.StatusBadRequest)
			return
		}
		if g.Health == nil || g.RetryCertificate == nil {
			http.Error(w, "certificate retry unavailable", http.StatusServiceUnavailable)
			return
		}
		if !g.Health.RetryContext(g.RetryContext, body.Domain, g.RetryCertificate) {
			http.Error(w, "retry unavailable; wait one minute after the previous attempt", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("GET /api/activity", func(w http.ResponseWriter, r *http.Request) {
		domain := r.URL.Query().Get("domain")
		if !hasDomain(g.Routes(), domain) {
			http.NotFound(w, r)
			return
		}
		activity := g.Activity.Snapshot(domain)
		countries := map[string]Country{}
		if g.Geo != nil && g.Geo.Enabled() && r.URL.Query().Get("geolocation") == "enabled" {
			countries = g.Geo.Countries(activity.Clients)
		}
		blocked, ranges, revision, uncertain := g.Blocks.activityBlocks(activity.Clients)
		json.NewEncoder(w).Encode(map[string]any{"activity": activity, "countries": countries, "blockedIPs": blocked, "blockedRanges": ranges, "blockingAvailable": g.Blocks != nil, "blocksRevision": revision, "blockStorageWarning": ui.StorageWarning("IP block change", uncertain)})
	})
	mux.HandleFunc("GET /api/geolocation", func(w http.ResponseWriter, r *http.Request) {
		if g.Geo == nil {
			http.Error(w, "geolocation unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		enabled, persisted := g.Geo.preference()
		_ = json.NewEncoder(w).Encode(map[string]bool{"enabled": enabled, "persisted": persisted})
	})
	mux.HandleFunc("PUT /api/geolocation", func(w http.ResponseWriter, r *http.Request) {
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
			if !*body.Enabled && !errors.Is(err, statefile.ErrDurability) {
				slog.Error("save country lookup preference", "error", err)
				http.Error(w, "Country lookups stopped for this run. Save again before restarting.", http.StatusInternalServerError)
				return
			}
			ui.StorageError(w, "Country lookup preference", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PUT /api/routes", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 256*1024)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		var routes []Route
		if err := dec.Decode(&routes); err != nil || routes == nil {
			http.Error(w, "invalid route JSON", http.StatusBadRequest)
			return
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			http.Error(w, "unexpected trailing data", http.StatusBadRequest)
			return
		}
		for i := range routes {
			if routes[i].BasicAuthUser == "" {
				continue
			}
			if strings.HasPrefix(routes[i].BasicAuthPassword, "bcrypt:") {
				http.Error(w, "password verifier is not accepted from clients", http.StatusBadRequest)
				return
			}
			// Blank keeps the stored verifier and is checked after the merge below.
			if password := routes[i].BasicAuthPassword; password != "" && len(password) < MinBasicAuthPassword {
				http.Error(w, "basic authentication password must be at least "+strconv.Itoa(MinBasicAuthPassword)+" bytes", http.StatusBadRequest)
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
				http.Error(w, "edit "+routes[i].Domain+" and select its Tailscale device before enabling it", http.StatusBadRequest)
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
				http.Error(w, "confirm removal of site authentication", http.StatusConflict)
				return
			}
		}
		if err := Validate(routes); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		storedRoutes, err := PersistedRoutes(routes)
		if err != nil {
			http.Error(w, "could not secure route credentials", http.StatusInternalServerError)
			return
		}
		err = saveRoutes(&g.routeWriter, path, storedRoutes)
		if statefile.Applied(err) {
			g.replace(storedRoutes)
			slog.Info("routes updated", "actor", AdminIdentity(r.Context()), "count", len(routes))
		}
		if err != nil {
			ui.StorageError(w, "Service changes", err)
			return
		}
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
			http.Error(w, "invalid host", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !ui.ValidConsoleRequest(r, origin) {
			http.Error(w, "invalid request origin or content type", http.StatusForbidden)
			return
		}
		who, err := identify(r.Context(), r.RemoteAddr)
		if err != nil || who == "" {
			// Distinguish a rejected administrator from a forbidden operation
			// so clients can discard privileged data on loss of access.
			w.Header().Set("X-TS-Egress-Access", "denied")
			http.Error(w, "not authorized", http.StatusForbidden)
			return
		}
		ctx := context.WithValue(r.Context(), adminAccessKey{}, who)
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func hasDomain(routes []Route, domain string) bool {
	for _, route := range routes {
		if route.Domain == domain {
			return true
		}
	}
	return false
}
