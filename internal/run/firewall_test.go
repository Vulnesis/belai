package run

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vulnesis/belai/internal/firewall"
	"github.com/vulnesis/belai/internal/nonce"
	"github.com/vulnesis/belai/internal/provider"
	"github.com/vulnesis/belai/internal/wire"
)

// The nonce-mode header goes out only on a Vulnetix route whose gateway
// issued every nonce the pool holds: canonical when that gateway advertised
// it, enforce otherwise.
func TestApplyFirewallNonceMode(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(nonce.NonceResponse{Nonces: []string{"n1"}})
	}))
	defer gw.Close()
	remote := nonce.New()
	if _, err := remote.SeedFromEndpoints(gw.Client(), []nonce.Endpoint{nonce.BearerEndpoint("vulnetix", gw.URL, "k")}, 1); err != nil {
		t.Fatal(err)
	}
	cgw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(nonce.NonceResponse{Nonces: []string{"n1"}, Modes: []string{"observe", "enforce", "canonical"}})
	}))
	defer cgw.Close()
	canon := nonce.New()
	if _, err := canon.SeedFromEndpoints(cgw.Client(), []nonce.Endpoint{nonce.BearerEndpoint("vulnetix", cgw.URL, "k")}, 1); err != nil {
		t.Fatal(err)
	}
	local := nonce.New()
	_ = local.Seed(1)

	vx := &firewall.Route{Instance: "vulnetix", AdapterID: "vulnetix"}
	cases := []struct {
		name string
		cfg  Config
		pool *nonce.Pool
		want string
	}{
		{"remote pool from this gateway", Config{BaseURL: gw.URL, Firewall: vx}, remote, "enforce"},
		{"gateway advertising canonical", Config{BaseURL: cgw.URL, Firewall: vx}, canon, "canonical"},
		{"local pool", Config{BaseURL: gw.URL, Firewall: vx}, local, ""},
		{"remote pool from elsewhere", Config{BaseURL: "https://other.example", Firewall: vx}, remote, ""},
		{"custom firewall", Config{BaseURL: gw.URL, Firewall: &firewall.Route{AdapterID: "custom"}}, remote, ""},
		{"direct", Config{BaseURL: gw.URL}, remote, ""},
	}
	for _, tc := range cases {
		h := http.Header{}
		applyFirewall(withNoncePool(context.Background(), tc.pool), tc.cfg, h)
		if got := h.Get(firewall.HeaderNonceMode); got != tc.want {
			t.Errorf("%s: nonce mode = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A Keleustes broker serves the nonce protocol itself: its provider sends the
// mode only when the pool came from that broker's own /v1/nonces, and never
// through a firewall route.
func TestBrokerNonceMode(t *testing.T) {
	br := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(nonce.NonceResponse{Nonces: []string{"n1"}, Modes: []string{"observe", "enforce", "canonical"}})
	}))
	defer br.Close()
	pool := nonce.New()
	if _, err := pool.SeedFromEndpoints(br.Client(), []nonce.Endpoint{nonce.BearerEndpoint("local-gemma", br.URL+"/v1", "k")}, 1); err != nil {
		t.Fatal(err)
	}
	local := nonce.New()
	_ = local.Seed(1)
	cfg := Config{Provider: "local-gemma", Kind: provider.KindKeleustesBroker, BaseURL: br.URL + "/v1", APIKey: "k", API: wire.SurfaceOpenAIChat, Auth: provider.AuthBearer, Model: "gemma"}
	for _, tc := range []struct {
		name string
		cfg  Config
		pool *nonce.Pool
		want string
	}{
		{"broker pool", cfg, pool, "canonical"},
		{"local pool", cfg, local, ""},
		{"other kind", func() Config { c := cfg; c.Kind = "openai-compatible"; return c }(), pool, ""},
	} {
		factory, _, err := newRequestFactory(tc.cfg, "sys", []Turn{{Role: "user", Content: "hi"}}, true, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		req, err := factory(withNoncePool(context.Background(), tc.pool))
		if err != nil {
			t.Fatal(err)
		}
		if got := req.Header.Get(firewall.HeaderNonceMode); got != tc.want {
			t.Errorf("%s: nonce mode = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A keleustes-broker provider with a relay base URL builds its request
// through the run path (the profile carries its kind), and the same URL on
// any other kind is refused.
func TestRelayBaseURLReachesTheRequestFactory(t *testing.T) {
	cfg := Config{Provider: "local-gemma", Kind: provider.KindKeleustesBroker, BaseURL: "keleustes-relay://gemma/v1", APIKey: "k", API: wire.SurfaceOpenAIChat, Auth: provider.AuthBearer, Model: "gemma"}
	factory, _, err := newRequestFactory(cfg, "sys", []Turn{{Role: "user", Content: "hi"}}, true, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	req, err := factory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.Scheme != "keleustes-relay" || req.URL.Host != "gemma" || req.URL.Path != "/v1/chat/completions" {
		t.Errorf("url = %s", req.URL)
	}
	other := cfg
	other.Kind = "openai-compatible"
	bad, _, err := newRequestFactory(other, "sys", []Turn{{Role: "user", Content: "hi"}}, true, nil, nil)
	if err == nil {
		_, err = bad(context.Background())
	}
	if err == nil {
		t.Error("a relay url on another kind was accepted")
	}
}
