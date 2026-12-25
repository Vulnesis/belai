package mcp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/vulnesis/belai/internal/config"
)

// vulnetixServer serves the fake MCP server over TLS and returns a client
// that dials it for any host, so a real https://mcp.vulnes.is URL reaches it.
func vulnetixServer(t *testing.T) *http.Client {
	t.Helper()
	plain := serveHTTP(t, false)
	t.Cleanup(plain.Close)
	srv := httptest.NewTLSServer(plain.Config.Handler)
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return &http.Client{Transport: &http.Transport{
		// httptest certificates name example.com; verify against that name.
		TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "example.com", MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
}

func TestVulnetixRefResolvesForVulnetixHost(t *testing.T) {
	hc := vulnetixServer(t)
	calls := 0
	m := Start(context.Background(), &config.MCPSettings{Servers: map[string]config.MCPServer{
		"fake": {Transport: "http", URL: "https://mcp.vulnes.is/mcp", Headers: map[string]string{"Authorization": VulnetixCLIRef}},
	}}, Options{HTTPClient: hc, VulnetixAuth: func() (string, error) { calls++; return "Bearer tok", nil }})
	defer m.Close()
	checkEcho(t, m)
	if calls != 1 {
		t.Fatalf("credential resolved %d times, want once per dial", calls)
	}
}

func TestVulnetixRefGuard(t *testing.T) {
	auth := func() (string, error) { return "ApiKey org:secret", nil }
	m := &Manager{opts: Options{VulnetixAuth: auth}}
	for _, tc := range []struct {
		url, header string
	}{
		{"https://evil.example.com/mcp", "Authorization"},
		{"http://mcp.vulnes.is/mcp", "Authorization"},
		{"https://mcp.vulnes.is.evil.com/mcp", "Authorization"},
		{"https://notvulnes.is/mcp", "Authorization"},
		{"https://user@mcp.vulnes.is/mcp", "Authorization"},
		{"https://mcp.vulnes.is/mcp", "X-Leak"},
	} {
		if h, err := m.resolveHeaders("v", tc.url, map[string]string{tc.header: VulnetixCLIRef}); err == nil {
			t.Errorf("%s %s: resolved to %v", tc.url, tc.header, h)
		}
	}
	h, err := m.resolveHeaders("v", "https://mcp.vulnes.is/mcp", map[string]string{"authorization": VulnetixCLIRef, "X-Other": "v"})
	if err != nil || h["authorization"] != "ApiKey org:secret" || h["X-Other"] != "v" {
		t.Fatalf("h = %v err = %v", h, err)
	}
}

func TestVulnetixRefMissingCredentialFails(t *testing.T) {
	m := Start(context.Background(), &config.MCPSettings{Servers: map[string]config.MCPServer{
		"vulnetix": {Transport: "http", URL: "https://mcp.vulnes.is/mcp", Headers: map[string]string{"Authorization": VulnetixCLIRef}},
	}}, Options{VulnetixAuth: func() (string, error) { return "", errors.New("no Vulnetix credential found") }})
	defer m.Close()
	st := m.Status()
	if len(st) != 1 || st[0].State != StateFailed || !strings.Contains(st[0].Err, "/vulnetix setup") {
		t.Fatalf("status = %+v", st)
	}
}

func TestUpsertAndRemove(t *testing.T) {
	hc := vulnetixServer(t)
	m := Start(context.Background(), nil, Options{HTTPClient: hc, VulnetixAuth: func() (string, error) { return "Bearer tok", nil }})
	defer m.Close()
	err := m.Upsert(context.Background(), "fake", config.MCPServer{
		Transport: "http", URL: "https://mcp.vulnes.is/mcp", Headers: map[string]string{"Authorization": VulnetixCLIRef},
	})
	if err != nil {
		t.Fatal(err)
	}
	checkEcho(t, m)
	m.Remove("fake")
	if len(m.Tools()) != 0 || len(m.Status()) != 0 {
		t.Fatal("removed server still listed")
	}
}

// A server saved before the domain changed is dialled at its present host, and
// the credential goes nowhere else.
func TestVulnetixSavedFormerHost(t *testing.T) {
	var mu sync.Mutex
	var hosts []string
	hc := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		hosts = append(hosts, r.URL.Host+" "+r.Header.Get("Authorization"))
		return nil, errors.New("offline")
	})}
	m := Start(context.Background(), &config.MCPSettings{Servers: map[string]config.MCPServer{
		"vulnetix": {Transport: "http", URL: "https://mcp.vulnetix.com/mcp", Headers: map[string]string{"Authorization": VulnetixCLIRef}},
		"other":    {Transport: "http", URL: "https://mcp.vulnetix.app/mcp", Headers: map[string]string{"Authorization": VulnetixCLIRef}},
	}}, Options{HTTPClient: hc, VulnetixAuth: func() (string, error) { return "Bearer tok", nil }})
	m.ready.Wait()
	m.Close()
	if len(hosts) == 0 {
		t.Fatal("the saved server was not dialled")
	}
	for _, h := range hosts {
		if h != "mcp.vulnes.is Bearer tok" {
			t.Errorf("request to %q", h)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
