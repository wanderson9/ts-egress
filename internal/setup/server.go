package setup

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	"ts-egress/internal/gateway"
	"ts-egress/internal/statefile"
	"ts-egress/internal/ui"
)

type Status struct {
	State                 string     `json:"state"`
	KeyExpiry             *time.Time `json:"keyExpiry,omitempty"`
	AuthURL               string     `json:"authURL,omitempty"`
	AdminURL              string     `json:"adminURL,omitempty"`
	AdminRecoveryRequired bool       `json:"adminRecoveryRequired,omitempty"`
	Error                 string     `json:"error,omitempty"`
	Peers                 []Peer     `json:"peers"`
	MagicDNS              bool       `json:"magicDNS"`
	HTTPS                 bool       `json:"https"`
}
type Peer struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	IPs    []string `json:"ips"`
	Online bool     `json:"online"`
}
type Runtime interface {
	Connect()
	Status(context.Context) Status
}
type session struct{ expires time.Time }
type tailnetKey struct{}

// Tailnet is used only behind the gateway's Host + WhoIs authorization wrapper.
func (s *Server) Tailnet() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), tailnetKey{}, true)))
	})
}

type Server struct {
	store              *Store
	runtime            Runtime
	mu                 sync.Mutex
	credentialsMu      sync.Mutex // Serializes local mutations with session issuance and revocation.
	sessions           map[string]session
	nextLogin          time.Time
	nextPasswordChange time.Time
	setupToken         string
}

func New(store *Store, runtime Runtime) *Server {
	return &Server{store: store, runtime: runtime, sessions: map[string]session{}, setupToken: token()}
}

// SetupToken proves that whoever claims an unclaimed gateway can read its private state,
// not merely reach the setup listener. It is regenerated at every start.
func (s *Server) SetupToken() string { return s.setupToken }
func (s *Server) authenticated(r *http.Request) bool {
	c, err := r.Cookie("ts_egress_session")
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.sessions[c.Value]
	if ok && time.Now().Before(v.expires) {
		return true
	}
	delete(s.sessions, c.Value)
	return false
}
func (s *Server) issue(w http.ResponseWriter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Bound session memory, and invalidate previous sessions on a new login.
	t := token()
	s.sessions = map[string]session{t: {expires: time.Now().Add(8 * time.Hour)}}
	http.SetCookie(w, &http.Cookie{Name: "ts_egress_session", Value: t, Path: "/api/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 8 * 3600})
}

func (s *Server) requireSession(w http.ResponseWriter, r *http.Request) bool {
	if !s.authenticated(r) {
		http.Error(w, "sign in required", http.StatusUnauthorized)
		return false
	}
	return true
}

// lockSession rechecks authorization after any blocking reads. A logout or
// new login can revoke the session while a request body is arriving.
// On success the caller holds credentialsMu until the mutation completes.
func (s *Server) lockSession(w http.ResponseWriter, r *http.Request) bool {
	s.credentialsMu.Lock()
	if !s.requireSession(w, r) {
		s.credentialsMu.Unlock()
		return false
	}
	return true
}

// Caller holds credentialsMu.
func (s *Server) revokeSessions(w http.ResponseWriter) {
	s.mu.Lock()
	clear(s.sessions)
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "ts_egress_session", Path: "/api/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("unexpected trailing JSON")
	}
	return nil
}
func localHost(host string) bool {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		return false
	}
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	private, _ := r.Context().Value(tailnetKey{}).(bool)
	if !private && r.URL.Path == "/settings" {
		http.Error(w, "settings are available through the tailnet dashboard", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	ui.SetSecurityPolicy(w)
	// Docker DNAT changes RemoteAddr; the host port must be published on loopback.
	// Reject non-loopback Host headers as a second layer, including DNS rebinding.
	if !private && !localHost(r.Host) {
		http.Error(w, "use localhost or an SSH tunnel for the setup console", http.StatusForbidden)
		return
	}
	origin := "http://" + r.Host
	if private {
		origin = "https://" + r.Host
	}
	if !ui.ValidConsoleRequest(r, origin) {
		http.Error(w, "invalid request origin or content type", http.StatusForbidden)
		return
	}
	if r.Method == "GET" && r.URL.Path == "/api/setup/session" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]bool{"claimed": s.store.Get().PasswordHash != "", "authenticated": private || s.authenticated(r), "tailnet": private})
		return
	}
	// Seal is persistent: a process restart or temporary tailnet outage must not
	// reopen local management. The local console retains only login, handoff
	// status and reauthentication, never service/configuration writes.
	if !private && s.store.Get().TailnetOnly && (r.URL.Path == "/dashboard" || r.URL.Path == "/api/status" || r.URL.Path == "/api/routes" || r.URL.Path == "/api/activity" || r.URL.Path == "/api/certificate/retry" || r.URL.Path == "/api/setup/settings") {
		http.Error(w, "management is available only through the tailnet", http.StatusForbidden)
		return
	}
	if r.Method == "POST" && (r.URL.Path == "/api/setup/claim" || r.URL.Path == "/api/setup/login") {
		if private {
			http.Error(w, "use Tailscale identity", http.StatusForbidden)
			return
		}
		s.mu.Lock()
		if time.Now().Before(s.nextLogin) {
			s.mu.Unlock()
			http.Error(w, "try again shortly", http.StatusTooManyRequests)
			return
		}
		s.nextLogin = time.Now().Add(time.Second)
		s.mu.Unlock()
		var body struct {
			Password   string `json:"password"`
			SetupToken string `json:"setupToken"`
		}
		if decode(w, r, &body) != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		s.credentialsMu.Lock()
		defer s.credentialsMu.Unlock()
		if r.URL.Path == "/api/setup/claim" {
			if s.store.Get().PasswordHash == "" && subtle.ConstantTimeCompare([]byte(body.SetupToken), []byte(s.setupToken)) != 1 {
				http.Error(w, "invalid setup token; read setup-token in the state directory", http.StatusForbidden)
				return
			}
			err := s.store.Claim(body.Password)
			if statefile.Applied(err) {
				if removeErr := s.removeToken(); removeErr != nil {
					slog.Warn("remove consumed setup token", "error", removeErr)
				}
			}
			if err != nil {
				settingsError(w, "Administrator password", err)
				return
			}
		} else {
			if len(body.Password) > 72 || bcrypt.CompareHashAndPassword([]byte(s.store.Get().PasswordHash), []byte(body.Password)) != nil {
				http.Error(w, "invalid password", http.StatusForbidden)
				return
			}
		}
		s.issue(w)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/dashboard") {
		if !private && !s.requireSession(w, r) {
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/version":
			ui.VersionInfo(w, r)
		case r.Method == "POST" && r.URL.Path == "/api/setup/tailscale/logout":
			if !private {
				http.Error(w, "use the tailnet dashboard", http.StatusForbidden)
				return
			}
			runtime, ok := s.runtime.(interface{ Logout(context.Context) error })
			if !ok {
				http.Error(w, "logout unavailable", http.StatusServiceUnavailable)
				return
			}
			// Accepted, not completed: logout may tear down this response's
			// connection. Keep the node alive for local reauthentication.
			w.WriteHeader(http.StatusAccepted)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			go func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Second)
				defer cancel()
				_ = runtime.Logout(ctx) // Runtime records failures in connection status.
			}()
		case r.Method == "POST" && r.URL.Path == "/api/setup/connect":
			if private {
				http.Error(w, "use the local console", http.StatusForbidden)
				return
			}
			if !s.lockSession(w, r) {
				return
			}
			defer s.credentialsMu.Unlock()
			if !s.store.Get().Connect {
				http.Error(w, "save connection settings first", http.StatusBadRequest)
				return
			}
			s.runtime.Connect()
			w.WriteHeader(http.StatusAccepted)
		case r.Method == "POST" && r.URL.Path == "/api/setup/reauthenticate":
			if private || !s.store.Get().Connect {
				http.Error(w, "use the configured local console", http.StatusForbidden)
				return
			}
			runtime, ok := s.runtime.(interface{ Reauthenticate(context.Context) error })
			if !ok {
				http.Error(w, "reauthentication unavailable", http.StatusServiceUnavailable)
				return
			}
			if !s.lockSession(w, r) {
				return
			}
			err := func() error {
				defer s.credentialsMu.Unlock()
				ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
				defer cancel()
				return runtime.Reauthenticate(ctx)
			}()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			// Return the authorization URL so the console can open it directly.
			// It can take a moment to appear after the login request.
			authURL := ""
			deadline := time.Now().Add(3 * time.Second)
			for authURL == "" && time.Now().Before(deadline) {
				authURL = s.runtime.Status(r.Context()).AuthURL
				if authURL == "" {
					time.Sleep(100 * time.Millisecond)
				}
			}
			if !s.requireSession(w, r) {
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"authURL": authURL})
		case r.Method == "POST" && r.URL.Path == "/api/setup/logout":
			if private {
				http.Error(w, "use the local console", http.StatusForbidden)
				return
			}
			if !s.lockSession(w, r) {
				return
			}
			defer s.credentialsMu.Unlock()
			s.revokeSessions(w)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "GET" && r.URL.Path == "/api/setup/status":
			w.Header().Set("Content-Type", "application/json")
			settings, revision, uncertain := s.store.snapshot()
			w.Header().Set("ETag", `"`+strconv.FormatUint(revision, 10)+`"`)
			st := s.runtime.Status(r.Context())
			if !private && !s.requireSession(w, r) {
				return
			}
			if private {
				st.AuthURL = ""
				st.AdminRecoveryRequired = false
			}
			if !private {
				st.Peers = []Peer{}
			}
			if !private && settings.TailnetOnly {
				settings.Admins = nil
				settings.Email = ""
			}
			json.NewEncoder(w).Encode(map[string]any{"settings": settings, "settingsRevision": revision, "tailnet": st, "identity": gateway.AdminIdentity(r.Context()), "storageWarning": ui.StorageWarning("Gateway settings", uncertain)})
		case r.Method == "POST" && r.URL.Path == "/api/setup/password":
			if private {
				http.Error(w, "change password from the local console", http.StatusForbidden)
				return
			}
			var body struct {
				Current string `json:"current"`
				Next    string `json:"next"`
			}
			if decode(w, r, &body) != nil {
				http.Error(w, "invalid JSON", http.StatusBadRequest)
				return
			}
			if !s.lockSession(w, r) {
				return
			}
			defer s.credentialsMu.Unlock()
			if time.Now().Before(s.nextPasswordChange) {
				http.Error(w, "try again shortly", http.StatusTooManyRequests)
				return
			}
			s.nextPasswordChange = time.Now().Add(time.Second)
			err := s.store.ChangePassword(body.Current, body.Next)
			if statefile.Applied(err) {
				s.revokeSessions(w)
			}
			if err != nil {
				settingsError(w, "Administrator password", err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "PUT" && r.URL.Path == "/api/setup/settings":
			var v Settings
			if decode(w, r, &v) != nil {
				http.Error(w, "invalid settings JSON", http.StatusBadRequest)
				return
			}
			if !private {
				if !s.lockSession(w, r) {
					return
				}
				defer s.credentialsMu.Unlock()
			}
			current, observed := s.store.Snapshot()
			if !private && current.TailnetOnly {
				http.Error(w, "use the tailnet dashboard", http.StatusForbidden)
				return
			}
			needsConfirm := private && requiresAdminConfirmation(current.Admins, v.Admins, gateway.AdminIdentity(r.Context()))
			confirmed := r.Header.Get("X-Confirm-Admin-Lockout") == "1"
			if len(v.Admins) == 0 && (len(current.Admins) > 0 || v.OpenAccess && !current.OpenAccess) {
				needsConfirm = true
				confirmed = r.Header.Get("X-Confirm-Admin-Change") == "1"
			}
			if needsConfirm && !confirmed {
				http.Error(w, "administrator change needs explicit confirmation", http.StatusConflict)
				return
			}
			revision, err := strconv.ParseUint(r.Header.Get("If-Match"), 10, 64)
			if err != nil || revision != observed {
				http.Error(w, "settings changed; reload before saving", http.StatusConflict)
				return
			}
			save := func() error { return s.store.UpdateAtRevision(v, revision, true) }
			if private && current.AcceptTerms != v.AcceptTerms {
				err = gateway.WithConfirmedPublicHTTPS(r, save)
			} else {
				err = save()
			}
			if err == gateway.ErrReviewRoutes {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			if v.Connect && statefile.Applied(err) {
				s.runtime.Connect()
			}
			if err != nil {
				settingsError(w, "Gateway settings", err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/dashboard" || r.URL.Path == "/api/routes" || r.URL.Path == "/api/status" || r.URL.Path == "/api/activity" || r.URL.Path == "/api/certificate/retry":
			http.Error(w, "use the tailnet dashboard", http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
		return
	}
	if r.Method != "GET" {
		http.NotFound(w, r)
		return
	}
	ui.Serve(w, r, "setup")
}

func settingsError(w http.ResponseWriter, subject string, err error) {
	switch {
	case errors.Is(err, statefile.ErrNotSaved), errors.Is(err, statefile.ErrDurability):
		ui.StorageError(w, subject, err)
	case strings.Contains(err.Error(), "settings changed"):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

func excludesAdmin(admins []string, actor string) bool {
	if actor == "" || len(admins) == 0 {
		return false
	}
	for _, a := range admins {
		if strings.TrimSpace(a) == actor {
			return false
		}
	}
	return true
}

// An empty allowlist permits every untagged tailnet user, so moving from a
// restricted list to empty is a security-sensitive public exposure change.
func requiresAdminConfirmation(current, next []string, actor string) bool {
	return len(current) > 0 && len(next) == 0 || excludesAdmin(next, actor)
}
