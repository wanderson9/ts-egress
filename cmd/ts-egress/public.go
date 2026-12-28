package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
	"ts-egress/internal/gateway"
	"ts-egress/internal/setup"
)

// publicServers keeps the same eligibility check on the certificate cache,
// automatic issuance, manual retries and resumed TLS sessions. A cached
// certificate alone is never permission to serve a domain.
func publicServers(ctx context.Context, store *setup.Store, g *gateway.Gateway, manager *autocert.Manager) (*http.Server, *http.Server) {
	check := func(ctx context.Context, domain string) error {
		if err := g.Allows(ctx, domain); err != nil {
			return err
		}
		if !store.Get().AcceptTerms {
			return errors.New("certificate terms not accepted")
		}
		return nil
	}
	manager.Prompt = func(string) bool { return store.Get().AcceptTerms }
	manager.HostPolicy = check
	// The first account can be registered after initial setup. Do not change
	// the manager's contact while an issuance is in progress.
	var initContact sync.Once
	get := func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		initContact.Do(func() { manager.Email = store.Get().Email })
		return manager.GetCertificate(hello)
	}

	config := manager.TLSConfig()
	config.MinVersion = tls.VersionTLS12
	config.VerifyConnection = func(cs tls.ConnectionState) error {
		// A resumed session can skip GetCertificate. Policy may also change
		// during a slow issuance.
		return check(ctx, cs.ServerName)
	}
	// Slow first-time issuance must leave room for validation handshakes.
	pending := make(chan struct{}, 128)
	config.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		name := strings.ToLower(hello.ServerName)
		if err := check(ctx, name); err != nil {
			return nil, err
		}
		if len(hello.SupportedProtos) == 1 && hello.SupportedProtos[0] == acme.ALPNProto {
			return get(hello)
		}
		select {
		case pending <- struct{}{}:
			defer func() { <-pending }()
		default:
			return nil, errors.New("too many pending certificate requests")
		}
		job := g.Health.StartIssuance(name)
		defer job.Finish(g.Health)
		cert, err := get(hello)
		job.Complete(g.Health, cert, err)
		return cert, err
	}
	g.RetryCertificate = func(jobCtx context.Context, domain string) (*tls.Certificate, error) {
		if err := check(jobCtx, domain); err != nil {
			return nil, err
		}
		type result struct {
			cert *tls.Certificate
			err  error
		}
		done := make(chan result, 1)
		// autocert uses its own five-minute context. Detach our waiter on
		// cancellation so an obsolete job cannot publish stale health.
		go func() {
			cert, err := get(&tls.ClientHelloInfo{
				ServerName:        domain,
				SupportedVersions: []uint16{tls.VersionTLS13, tls.VersionTLS12},
				CipherSuites:      []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
				SupportedCurves:   []tls.CurveID{tls.CurveP256},
				SignatureSchemes:  []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
			})
			done <- result{cert, err}
		}()
		select {
		case <-jobCtx.Done():
			return nil, jobCtx.Err()
		case r := <-done:
			return r.cert, r.err
		}
	}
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
	secure.TLSConfig = config
	return plain, secure
}
