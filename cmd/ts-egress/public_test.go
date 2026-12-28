package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
	"ts-egress/internal/gateway"
	"ts-egress/internal/setup"
)

func TestPublicCertificateConsent(t *testing.T) {
	const domain = "notes.example.test"
	ctx := t.Context()
	store, err := setup.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Claim("disposable password"); err != nil {
		t.Fatal(err)
	}
	consent := func(accept bool) {
		t.Helper()
		v := store.Get()
		v.Email = "test@example.test"
		v.AcceptTerms = accept
		if err := store.Update(v); err != nil {
			t.Fatal(err)
		}
	}
	consent(true)
	dir := t.TempDir()
	cache := autocert.DirCache(dir)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{domain},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour),
	}
	leaf, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	encoded := append(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf})...)
	if err := cache.Put(ctx, domain, encoded); err != nil {
		t.Fatal(err)
	}
	g := gateway.New(nil)
	defer g.CloseIdleConnections()
	g.Health = gateway.NewHealth(dir)
	defer g.Health.Close()
	routes := []gateway.Route{{Domain: domain, Upstream: "http://notes", Enabled: true, PeerID: "test-node"}}
	g.Replace(routes)
	// A cache miss cannot contact an external directory.
	manager := &autocert.Manager{Cache: cache, Client: &acme.Client{DirectoryURL: "offline://test"}}
	_, secure := publicServers(ctx, store, g, manager)
	hello := &tls.ClientHelloInfo{ServerName: strings.ToUpper(domain), CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256}}
	resumed := tls.ConnectionState{DidResume: true, ServerName: domain}
	check := func(allowed bool) {
		t.Helper()
		cert, err := secure.TLSConfig.GetCertificate(hello)
		if (err == nil) != allowed || (cert != nil) != allowed {
			t.Fatalf("handshake, allowed=%t, err=%v", allowed, err)
		}
		if err := secure.TLSConfig.VerifyConnection(resumed); (err == nil) != allowed {
			t.Fatalf("resumption, allowed=%t, err=%v", allowed, err)
		}
		if _, err := g.RetryCertificate(ctx, domain); (err == nil) != allowed {
			t.Fatalf("retry, allowed=%t, err=%v", allowed, err)
		}
	}
	check(true)
	if got := g.Health.Snapshot(routes)[domain].Certificate; got.State != "Valid" || got.Attempt != "Succeeded" {
		t.Fatalf("mixed-case SNI health = %+v", got)
	}
	consent(false)
	check(false)
	w := httptest.NewRecorder()
	secure.Handler.ServeHTTP(w, httptest.NewRequest("GET", "https://"+domain+"/", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("existing connection status=%d", w.Code)
	}
	consent(true)
	check(true)
	g.Replace(nil)
	check(false)
}
