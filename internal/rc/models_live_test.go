package rc

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/config"
)

func providerModels(t *testing.T, s config.Settings, configured []string, live func(string) []string, name string) []string {
	t.Helper()
	m := buildModelsLive(s, noState, noEnv, configured, live)
	for _, p := range m.Providers {
		if p.Name == name {
			return p.Models
		}
	}
	t.Fatalf("provider %s not advertised: %+v", name, m.Providers)
	return nil
}

func TestBuildModelsAddsALocalServersLiveModels(t *testing.T) {
	live := func(name string) []string {
		if name == "llama-server" {
			return []string{"nanbeige4.1-3b", "minicpm4.1-8b"}
		}
		return nil
	}
	got := providerModels(t, config.Settings{}, []string{"llama-server"}, live, "llama-server")
	for _, want := range []string{"default", "nanbeige4.1-3b", "minicpm4.1-8b"} {
		if !slices.Contains(got, want) {
			t.Fatalf("models = %v, missing %s", got, want)
		}
	}
	if got := providerModels(t, config.Settings{}, []string{"llama-server"}, nil, "llama-server"); slices.Contains(got, "nanbeige4.1-3b") {
		t.Fatalf("no live reader, yet %v", got)
	}
}

func TestBuildModelsListsACustomProvidersOwnModels(t *testing.T) {
	s := config.Settings{Providers: map[string]config.ProviderProfile{
		"local-nanbeige": {Kind: "keleustes-broker", Models: []config.ProviderModel{{ID: "nanbeige4.1-3b"}}},
	}}
	got := providerModels(t, s, []string{"local-nanbeige"}, nil, "local-nanbeige")
	if !slices.Contains(got, "nanbeige4.1-3b") {
		t.Fatalf("models = %v", got)
	}
}

func TestIsLocalServer(t *testing.T) {
	s := config.Settings{Providers: map[string]config.ProviderProfile{
		"gpu-box": {Kind: "llama-server"},
		"broker":  {Kind: "keleustes-broker"},
	}}
	for name, want := range map[string]bool{"gpu-box": true, "broker": false, "llama-server": true, "ollama": true, "anthropic": false} {
		if got := isLocalServer(s, name); got != want {
			t.Errorf("isLocalServer(%s) = %v, want %v", name, got, want)
		}
	}
}

func TestLiveCatalogueIsReadAtMostOncePerTTL(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	liveNow = func() time.Time { return now }
	t.Cleanup(func() { liveNow = time.Now; liveCache = map[string]liveEntry{} })
	calls := 0
	ok := func(context.Context) ([]string, error) { calls++; return []string{"a"}, nil }
	for range 3 {
		if got := liveCatalogue("srv", ok); !slices.Equal(got, []string{"a"}) {
			t.Fatalf("got %v", got)
		}
	}
	if calls != 1 {
		t.Fatalf("read %d times within the TTL", calls)
	}
	now = now.Add(liveTTL)
	liveCatalogue("srv", ok)
	if calls != 2 {
		t.Fatalf("not read again after the TTL: %d", calls)
	}

	// A server that is off: nothing, and no read again until liveRetry.
	fail := func(context.Context) ([]string, error) { calls++; return nil, errors.New("refused") }
	if got := liveCatalogue("off", fail); got != nil {
		t.Fatalf("got %v", got)
	}
	liveCatalogue("off", fail)
	if calls != 3 {
		t.Fatalf("a failed read was retried at once: %d", calls)
	}
	now = now.Add(liveRetry)
	liveCatalogue("off", fail)
	if calls != 4 {
		t.Fatalf("not retried after liveRetry: %d", calls)
	}
}
