package run

import (
	"testing"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/provider"
	"github.com/vulnesis/belai/internal/wire"
)

// A Keleustes relay provider is rebuilt from its kind: the classifier and
// guard copies of the main config must keep it, or every classified turn on a
// relayed local model fails before it starts.
func TestClassifierKeepsRelayProviderKind(t *testing.T) {
	main := Config{
		Provider: "local-gemma-4-e4b",
		BaseURL:  "keleustes-relay://gemma-4-e4b/v1",
		APIKey:   "k",
		Model:    "gemma-4-e4b",
		API:      wire.Surface("openai-chat"),
		Auth:     provider.AuthBearer,
		Kind:     provider.KindKeleustesBroker,
	}
	cc, err := ResolveClassifier(main, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cc.Kind != provider.KindKeleustesBroker {
		t.Fatalf("ResolveClassifier kind = %q", cc.Kind)
	}
	cc, err = ResolveClassifier(main, &config.ClassifierSettings{Effort: "none"}, nil)
	if err != nil || cc.Kind != provider.KindKeleustesBroker {
		t.Fatalf("with settings: kind = %q, err %v", cc.Kind, err)
	}
	g := GuardConfig(main)
	if g.Kind != provider.KindKeleustesBroker {
		t.Fatalf("GuardConfig kind = %q", g.Kind)
	}
	if _, err := provider.NewFromProfile(g.Provider, provider.Profile{BaseURL: g.BaseURL, API: g.API, Auth: g.Auth, Kind: g.Kind}, g.APIKey); err != nil {
		t.Fatalf("guard provider: %v", err)
	}
	fast := main
	main.Routing.Fast = &fast
	main.Classifier = ClassifierConfig{Tier: config.ClassifierTierFast}
	if g := GuardConfig(main); g.Kind != provider.KindKeleustesBroker {
		t.Fatalf("fast-tier GuardConfig kind = %q", g.Kind)
	}
}
