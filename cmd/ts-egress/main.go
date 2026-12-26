package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/acme/autocert"
	"golang.org/x/term"
	"tailscale.com/client/local"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tsnet"
	"tailscale.com/types/key"
	"ts-egress/internal/gateway"
	"ts-egress/internal/setup"
)

func main() {
	if err := run(); err != nil {
		slog.Error("ts-egress stopped", "error", err)
		os.Exit(1)
	}
}

type runtime struct {
	ctx           context.Context
	cancelAttempt context.CancelFunc
	store         *setup.Store
	stateDir      string
	gateway       *gateway.Gateway
	mu            sync.RWMutex
	authMu        sync.Mutex
	ts            tailnetNode
	conns         map[*peerConn]bool
	epoch         uint64
	loggingOut    bool
	status        setup.Status
	starting      bool
	admin         *http.Server
	domain        string
	done          chan struct{}
	setup         *setup.Server
	newNode       func() tailnetNode
	attempt       uint64
	geo           *gateway.Geo
}

type tailnetNode interface {
	Start() error
	Close() error
	LocalClient() (*local.Client, error)
	Up(context.Context) (*ipnstate.Status, error)
	ListenTLS(string, string) (net.Listener, error)
	Dial(context.Context, string, string) (net.Conn, error)
}

func (rt *runtime) Connect() {
	rt.mu.Lock()
	if rt.starting {
		rt.mu.Unlock()
		return
	}
	rt.starting = true
	attemptCtx, cancel := context.WithCancel(rt.ctx)
	rt.cancelAttempt = cancel
	rt.attempt++
	attempt := rt.attempt
	rt.done = make(chan struct{})
	rt.status.State = "connecting"
	rt.status.Error = ""
	rt.status.AuthURL = ""
	rt.status.AdminURL = ""
	rt.mu.Unlock()
	go rt.connect(attemptCtx, rt.done, attempt)
}
func (rt *runtime) connect(attemptCtx context.Context, done chan struct{}, attempt uint64) {
	defer func() {
		rt.mu.Lock()
		if rt.attempt == attempt {
			rt.starting = false
			rt.ts = nil
			if rt.cancelAttempt != nil {
				rt.cancelAttempt()
				rt.cancelAttempt = nil
			}
			if rt.status.State != "error" && rt.status.State != "needs-login" {
				rt.status.State = "not-connected"
			}
			if rt.ctx.Err() != nil && rt.status.State != "error" {
				rt.status.State = "stopped"
			}
			rt.admin = nil
			rt.domain = ""
		}
		rt.mu.Unlock()
		close(done)
	}()
	defer func() {
		if v := recover(); v != nil {
			rt.mu.Lock()
			if rt.attempt == attempt {
				rt.status.State = "error"
				rt.status.Error = fmt.Sprint(v)
			}
			rt.mu.Unlock()
			slog.Error("tailnet lifecycle panic", "panic", v)
		}
	}()
	newTSNode := rt.newNode
	if newTSNode == nil {
		newTSNode = func() tailnetNode {
			return &tsnet.Server{
				Dir:      filepath.Join(rt.stateDir, "tailscale"),
				Hostname: rt.store.Get().Hostname,
				// tsnet prints interactive authorization URLs here by default.
				UserLogf: func(string, ...any) {},
			}
		}
	}
	ts := newTSNode()
	rt.mu.Lock()
	rt.ts = ts
	rt.mu.Unlock()
	fail := func(err error) {
		rt.mu.Lock()
		if rt.attempt == attempt {
			rt.status.State = "error"
			rt.status.Error = err.Error()
		}
		rt.mu.Unlock()
		slog.Error("tailnet startup", "error", err)
	}
	if err := ts.Start(); err != nil {
		_ = ts.Close()
		fail(err)
		return
	}
	defer func() { _ = ts.Close() }()
	defer rt.retireConnections(nil)
	lc, err := ts.LocalClient()
	if err != nil {
		fail(err)
		return
	}
	// Status reads the current login URL directly from the local client.
	if _, err := ts.Up(attemptCtx); err != nil {
		fail(err)
		return
	}
	var st *ipnstate.Status
	rt.mu.Lock()
	if rt.attempt == attempt {
		rt.status.AuthURL = ""
		rt.status.State = "connected"
	}
	rt.mu.Unlock()
	// HTTPS can be enabled in the Tailscale console after enrollment. Keep
	// checking instead of forcing a restart when those prerequisites are absent.
	for {
		st, err = lc.Status(attemptCtx)
		if err == nil && running(st) {
			if err := rt.store.BindTailnet(string(st.CurrentTailnet.StableID)); err != nil {
				fail(err)
				return
			}
			if len(st.CertDomains) > 0 && st.CurrentTailnet.MagicDNSEnabled {
				break
			}
		}
		select {
		case <-attemptCtx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
	// The dashboard is not listening yet, so nobody can be admitted before this.
	owner := ownerLogin(st)
	adopted, err := rt.store.AdoptOwner(owner, int64(st.Self.UserID))
	if err != nil {
		fail(fmt.Errorf("save Tailscale administrator: %w", err))
		return
	}
	if adopted {
		slog.Info("the Tailscale account that authorized this gateway is now its administrator", "login", owner)
	} else if settings := rt.store.Get(); len(settings.Admins) == 0 && !settings.OpenAccess {
		slog.Warn("this gateway is tagged and has no owning account, so the tailnet dashboard denies everyone; set administrators with -recover-admin -recover-admins")
	}
	domain := st.CertDomains[0]
	ln, err := ts.ListenTLS("tcp", ":443")
	if err != nil {
		fail(err)
		return
	}
	identify := func(ctx context.Context, addr string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		who, err := lc.WhoIs(ctx, addr)
		if err != nil {
			return "", err
		}
		st, err := lc.StatusWithoutPeers(ctx)
		if err != nil || !rt.trusted(st) {
			return "", errors.New("unverified tailnet")
		}
		login, err := adminLogin(rt.store.Get(), st.CurrentTailnet.MagicDNSSuffix, who.Node, who.UserProfile)
		if err != nil {
			return "", err
		}
		return login, rt.store.AuthorizeAdmin(login, int64(who.UserProfile.ID))
	}
	currentHost := func() (string, string) {
		ctx, cancel := context.WithTimeout(attemptCtx, 3*time.Second)
		defer cancel()
		st, err := lc.StatusWithoutPeers(ctx)
		if err != nil || !rt.trusted(st) || !st.CurrentTailnet.MagicDNSEnabled || len(st.CertDomains) == 0 {
			return "", ""
		}
		d := st.CertDomains[0]
		return d, "https://" + d
	}
	admin := server(rt.gateway.AdminWithHost(filepath.Join(rt.stateDir, "routes.json"), currentHost, identify, rt.setup.Tailnet()))
	admin.ReadTimeout = 15 * time.Second
	admin.WriteTimeout = 30 * time.Second
	if err := rt.store.Seal(); err != nil {
		ln.Close()
		fail(fmt.Errorf("lock local management: %w", err))
		return
	}
	rt.mu.Lock()
	rt.admin = admin
	rt.domain = domain
	rt.mu.Unlock()
	slog.Info("tailnet dashboard ready", "url", "https://"+domain)
	served := make(chan error, 1)
	go func() { served <- admin.Serve(ln) }()
	select {
	case err := <-served:
		if !errors.Is(err, http.ErrServerClosed) {
			fail(err)
		}
		_ = ln.Close()
		if errors.Is(err, http.ErrServerClosed) {
			fail(errors.New("tailnet dashboard stopped unexpectedly"))
		}
	case <-attemptCtx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := admin.Shutdown(shutdown); err != nil {
			admin.Close()
		}
		<-served
		_ = ln.Close()
	}
}
func (rt *runtime) Reauthenticate(ctx context.Context) error {
	rt.authMu.Lock()
	defer rt.authMu.Unlock()
	rt.mu.RLock()
	ts := rt.ts
	rt.mu.RUnlock()
	if ts == nil {
		rt.Connect()
		return nil
	}
	lc, err := ts.LocalClient()
	if err != nil {
		return err
	}
	st, err := lc.Status(ctx)
	if err != nil {
		return err
	}
	if st.BackendState != "NeedsLogin" && st.AuthURL == "" {
		return errors.New("Tailscale does not require authentication")
	}
	return lc.StartLoginInteractive(ctx)
}
func (rt *runtime) Disconnect() {
	rt.mu.Lock()
	if rt.cancelAttempt != nil {
		rt.cancelAttempt()
	}
	rt.mu.Unlock()
}
func (rt *runtime) Logout(ctx context.Context) (logoutErr error) {
	rt.authMu.Lock()
	defer rt.authMu.Unlock()
	defer func() {
		if logoutErr != nil {
			rt.mu.Lock()
			rt.status.Error = "Tailscale logout failed: " + logoutErr.Error()
			rt.mu.Unlock()
		}
		if rt.gateway != nil {
			rt.gateway.CloseIdleConnections()
		}
	}()
	rt.mu.RLock()
	ts := rt.ts
	rt.mu.RUnlock()
	if ts == nil {
		return errors.New("tailnet has not started")
	}
	lc, err := ts.LocalClient()
	if err != nil {
		return err
	}
	rt.mu.Lock()
	rt.loggingOut = true
	rt.mu.Unlock()
	defer func() { rt.mu.Lock(); rt.loggingOut = false; rt.mu.Unlock() }()
	rt.retireConnections(nil)
	if err := lc.Logout(ctx); err != nil {
		return err
	}
	rt.mu.Lock()
	rt.status.State = "needs-login"
	rt.status.AuthURL = ""
	rt.status.AdminURL = ""
	rt.status.Error = ""
	rt.domain = ""
	rt.mu.Unlock()
	// Request a fresh authorization URL now so the local console can offer a
	// single-click sign-in instead of requiring a second request.
	if err := lc.StartLoginInteractive(ctx); err != nil {
		slog.Warn("request Tailscale login URL", "error", err)
	}
	return nil
}
func (rt *runtime) Status(ctx context.Context) setup.Status {
	rt.mu.RLock()
	v := rt.status
	v.AuthURL, v.AdminURL = "", ""
	listening := rt.admin != nil
	ts := rt.ts
	rt.mu.RUnlock()
	v.Peers = []setup.Peer{}
	if ts == nil {
		return v
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	lc, err := ts.LocalClient()
	if err != nil {
		v.State = "unknown"
		v.Error = "Tailscale status unavailable: " + err.Error()
		return v
	}
	st, err := lc.Status(ctx)
	if err != nil {
		v.State = "unknown"
		v.Error = "Tailscale status unavailable: " + err.Error()
		return v
	}
	if st.Self != nil {
		v.KeyExpiry = st.Self.KeyExpiry
	}
	switch st.BackendState {
	case "NeedsLogin":
		v.State = "needs-login"
		v.AuthURL = st.AuthURL
		return v
	case "Running":
		if !rt.trusted(st) {
			v.State = "connecting"
			if listening {
				v.State = "error"
				v.Error = "Cannot verify the original tailnet or gateway key. Check Tailscale enrollment."
			}
			return v
		}
		v.State = "connected"
	default:
		v.AuthURL = st.AuthURL
		v.State = "connecting"
		return v
	}
	v.MagicDNS = st.CurrentTailnet.MagicDNSEnabled
	v.HTTPS = len(st.CertDomains) > 0
	if listening && v.MagicDNS && v.HTTPS {
		d := st.CertDomains[0]
		v.AdminURL = "https://" + d
		rt.mu.Lock()
		if rt.ts == ts && rt.admin != nil {
			rt.domain = d
		}
		rt.mu.Unlock()
	}
	for _, p := range st.Peer {
		if !eligiblePeer(p, st.CurrentTailnet.MagicDNSSuffix) {
			continue
		}
		peer := setup.Peer{ID: string(p.ID), Name: strings.TrimSuffix(p.DNSName, "."), Online: p.Online, IPs: []string{}}
		for _, ip := range p.TailscaleIPs {
			peer.IPs = append(peer.IPs, ip.String())
		}
		v.Peers = append(v.Peers, peer)
	}
	return v
}
func (rt *runtime) dialPeer(ctx context.Context, id, network, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rt.mu.RLock()
	ts := rt.ts
	epoch, loggingOut := rt.epoch, rt.loggingOut
	rt.mu.RUnlock()
	if ts == nil || loggingOut {
		return nil, errors.New("tailnet not connected")
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	lc, err := ts.LocalClient()
	if err != nil {
		return nil, err
	}
	st, err := lc.Status(ctx)
	if err != nil {
		return nil, err
	}
	if id == "" || !rt.trusted(st) {
		return nil, errors.New("missing device identity or unverified tailnet")
	}
	for k, p := range st.Peer {
		if !eligiblePeer(p, st.CurrentTailnet.MagicDNSSuffix) || string(p.ID) != id {
			delete(st.Peer, k)
		}
	}
	ip, err := peerAddress(st.Peer, host)
	if err != nil {
		return nil, err
	}
	conn, err := ts.Dial(ctx, network, net.JoinHostPort(ip, port))
	if err != nil {
		return nil, err
	}
	st, err = lc.Status(ctx)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return rt.track(conn, st, epoch, id, ip)
}

// ownerLogin returns the account that authorized this node. A tagged node belongs
// to its tags rather than to a user, so it has no owner to adopt.
func ownerLogin(st *ipnstate.Status) string {
	if st == nil || st.Self == nil || (st.Self.Tags != nil && st.Self.Tags.Len() > 0) {
		return ""
	}
	return st.User[st.Self.UserID].LoginName
}

// A name or IP must resolve to exactly one eligible peer.
func peerAddress(peers map[key.NodePublic]*ipnstate.PeerStatus, host string) (string, error) {
	var match string
	for _, peer := range peers {
		if peer == nil || len(peer.TailscaleIPs) == 0 {
			continue
		}
		full := strings.TrimSuffix(peer.DNSName, ".")
		short, _, _ := strings.Cut(full, ".")
		ip := peer.TailscaleIPs[0]
		found := host != "" && (strings.EqualFold(host, full) || strings.EqualFold(host, short))
		for _, addr := range peer.TailscaleIPs {
			if host == addr.String() {
				ip = addr
				found = true
				break
			}
		}
		if !found {
			continue
		}
		if !peerIP(ip) || match != "" {
			return "", errors.New("invalid or ambiguous Tailscale peer")
		}
		match = ip.String()
	}
	if match == "" {
		return "", fmt.Errorf("upstream %q is not a known tailnet peer", host)
	}
	return match, nil
}
func server(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 * 1024}
}
func run() error {
	recoverMode := flag.Bool("recover-admin", false, "reset the local administrator password and optionally set the Tailscale admin allowlist, then exit")
	recoveryAdmins := flag.String("recover-admins", "", "comma-separated replacement Tailscale administrator logins for -recover-admin; omit to preserve the current allowlist")
	state := flag.String("state-dir", "./data", "persistent state directory (Docker defaults to /data)")
	setupAddr := flag.String("setup", "127.0.0.1:8080", "local console address; publish on host loopback only")
	httpAddr := flag.String("http", ":80", "public HTTP/ACME address")
	httpsAddr := flag.String("https", ":443", "public HTTPS address")
	flag.Parse()
	lock, err := setup.LockState(*state)
	if err != nil {
		return err
	}
	defer lock.Close()
	store, err := setup.Open(*state)
	if err != nil {
		return err
	}
	if *recoverMode {
		if store.Get().PasswordHash == "" {
			return errors.New("cannot recover an unclaimed gateway; use first-run setup")
		}
		var admins []string
		if flag.Lookup("recover-admins").Value.String() != "" {
			admins = strings.Split(*recoveryAdmins, ",")
		}
		return recoverAdmin(store, admins)
	}

	geo := gateway.NewGeo(*state)
	routesPath := filepath.Join(*state, "routes.json")
	routes, err := gateway.Load(routesPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rt := &runtime{ctx: ctx, store: store, stateDir: *state, status: setup.Status{State: "not-connected"}, done: make(chan struct{})}
	rt.geo = geo
	g := gateway.New(nil)
	g.DialPeer = rt.dialPeer
	g.RetryContext = ctx
	g.Admission = gateway.NewAdmission(512)
	g.Geo = geo
	g.Blocks, err = gateway.OpenBlocks(filepath.Join(*state, "blocked-ips.json"))
	if err != nil {
		return err
	}
	g.Health = gateway.NewHealth(filepath.Join(*state, "certs"))
	g.Replace(routes)
	rt.gateway = g
	go g.MonitorBackends(ctx)
	g.Connection = func(ctx context.Context) map[string]any {
		st := rt.Status(ctx)
		return map[string]any{"configured": store.Get().Connect, "needsLogin": st.AuthURL != "" || st.State == "needs-login", "state": st.State}
	}
	go func() {
		tick := time.NewTicker(10 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				st := rt.Status(ctx)
				rt.retireConnections(st.Peers)
				peers := map[string]gateway.PeerHealth{}
				for _, p := range st.Peers {
					state := "Offline"
					if p.Online {
						state = "Online"
					}
					v := gateway.PeerHealth{ID: p.ID, State: state, Detail: "Tailscale host status; service availability is not probed"}
					peers[p.Name] = v
					peers[strings.Split(p.Name, ".")[0]] = v
					for _, ip := range p.IPs {
						peers[ip] = v
					}
				}
				g.Health.SetPeers(peers)
			}
		}
	}()
	rt.setup = setup.New(store, rt)
	if err := rt.setup.PrepareToken(); err != nil {
		return fmt.Errorf("prepare first-run token: %w", err)
	}
	if store.Get().PasswordHash == "" {
		slog.Info("read the one-time setup token on the gateway host", "file", filepath.Join(*state, "setup-token"))
	}
	local := server(rt.setup)
	local.ReadTimeout = 15 * time.Second
	local.WriteTimeout = 30 * time.Second
	manager := &autocert.Manager{Prompt: func(tos string) bool { return store.Get().AcceptTerms }, Cache: autocert.DirCache(filepath.Join(*state, "certs")), HostPolicy: func(ctx context.Context, host string) error {
		if !store.Get().AcceptTerms {
			return errors.New("accept certificate terms in setup first")
		}
		return g.Allows(ctx, host)
	}}
	// Read the contact from persistent settings for each new ACME account. The
	// manager is created after first-run settings exist, never with a stale email.
	var certMu sync.Mutex
	var active *autocert.Manager
	certificate := func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if err := g.Allows(ctx, hello.ServerName); err != nil {
			return nil, err
		}
		v := store.Get()
		if !v.AcceptTerms {
			return nil, errors.New("certificate terms not accepted")
		}
		certMu.Lock()
		if active == nil {
			manager.Email = v.Email
			active = manager
		}
		m := active
		certMu.Unlock()
		// ACME validation handshakes must not overwrite issuance state.
		challenge := len(hello.SupportedProtos) == 1 && hello.SupportedProtos[0] == "acme-tls/1"
		var issuance *gateway.Issuance
		if !challenge {
			issuance = g.Health.StartIssuance(hello.ServerName)
		}
		if issuance != nil {
			defer issuance.Finish(g.Health)
		}
		cert, err := m.GetCertificate(hello)
		if !challenge {
			issuance.Complete(g.Health, cert, err)
		}
		return cert, err
	}
	g.RetryCertificate = func(jobCtx context.Context, domain string) (*tls.Certificate, error) {
		if err := g.Allows(jobCtx, domain); err != nil {
			return nil, err
		}
		v := store.Get()
		if !v.AcceptTerms {
			return nil, errors.New("certificate terms not accepted")
		}
		certMu.Lock()
		if active == nil {
			manager.Email = v.Email
			active = manager
		}
		m := active
		certMu.Unlock()
		type result struct {
			cert *tls.Certificate
			err  error
		}
		done := make(chan result, 1)
		// autocert uses its own five-minute context, not ClientHelloInfo.Context.
		// Detach our waiter on cancellation; it must never publish stale health.
		go func() {
			cert, err := m.GetCertificate(&tls.ClientHelloInfo{ServerName: domain, SupportedVersions: []uint16{tls.VersionTLS13, tls.VersionTLS12}, CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256}, SupportedCurves: []tls.CurveID{tls.CurveP256}, SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256}})
			done <- result{cert, err}
		}()
		select {
		case <-jobCtx.Done():
			return nil, jobCtx.Err()
		case r := <-done:
			return r.cert, r.err
		}
	}
	tlsConfig := manager.TLSConfig()
	tlsConfig.MinVersion = tls.VersionTLS12
	tlsConfig.GetCertificate = certificate
	plain := server(manager.HTTPHandler(http.HandlerFunc(g.Redirect)))
	plain.ReadTimeout = 15 * time.Second
	plain.WriteTimeout = 15 * time.Second
	secure := server(gateway.IdleTimeout(g.Admission.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !store.Get().AcceptTerms {
			gateway.ErrorPage(w, r, http.StatusServiceUnavailable)
			return
		}
		g.ServeHTTP(w, r)
	}))))
	secure.TLSConfig = tlsConfig
	listeners := []net.Listener{}
	defer func() {
		for _, ln := range listeners {
			ln.Close()
		}
		g.CloseIdleConnections()
		g.Health.Close()
		geo.Close()
	}()
	for _, addr := range []string{*setupAddr, *httpAddr, *httpsAddr} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		listeners = append(listeners, ln)
	}
	errs := make(chan error, 3)
	go func() { errs <- local.Serve(listeners[0]) }()
	go func() { errs <- plain.Serve(listeners[1]) }()
	go func() { errs <- secure.ServeTLS(listeners[2], "", "") }()
	if store.Get().Connect {
		rt.Connect()
	}
	slog.Info("setup console ready", "address", listeners[0].Addr(), "note", "open http://localhost:8080; Docker must publish setup on host loopback only")
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-errs:
	}
	stop()
	rt.mu.RLock()
	admin := rt.admin
	rt.mu.RUnlock()
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for _, s := range []*http.Server{local, plain, secure, admin} {
		if s == nil {
			continue
		}
		wg.Add(1)
		go func(srv *http.Server) {
			defer wg.Done()
			if err := srv.Shutdown(shutdown); err != nil {
				srv.Close()
			}
		}(s)
	}
	wg.Wait()
	// Start/connect can still be unwinding; wait before accessing the node.
	rt.Disconnect()
	rt.mu.RLock()
	started := rt.starting
	done := rt.done
	rt.mu.RUnlock()
	if started {
		<-done
		rt.mu.RLock()
		ts := rt.ts
		rt.mu.RUnlock()
		if ts != nil {
			ts.Close()
		}
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		return nil
	}
	return serveErr
}

func recoverAdmin(store *setup.Store, admins []string) error {
	fmt.Fprint(os.Stderr, "New administrator password (12–72 bytes): ")
	password, err := readPassword(os.Stdin)
	if err != nil {
		return err
	}
	if len(password) < 12 || len(password) > 72 {
		return errors.New("password must be 12–72 bytes")
	}
	if err := store.RecoverAdmin(password, admins); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "Password reset. Restart ts-egress to invalidate existing sessions.")
	return nil
}

// readPassword keeps the password off the screen and out of terminal scrollback.
// Input piped from a file or script has no echo to suppress.
func readPassword(in *os.File) (string, error) {
	if fd := int(in.Fd()); term.IsTerminal(fd) {
		password, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(password), err
	}
	password, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && len(password) == 0 {
		return "", err
	}
	return strings.TrimRight(password, "\r\n"), nil
}
