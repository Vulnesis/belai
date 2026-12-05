package provider

import (
	"testing"

	"github.com/vulnesis/belai/internal/wire"
)

func TestRelayBaseURLIsTheBrokerKindsAlone(t *testing.T) {
	prof := Profile{BaseURL: "keleustes-relay://gemma/v1", Kind: KindKeleustesBroker, API: wire.SurfaceOpenAIChat, Auth: AuthBearer}
	p, err := NewFromProfile("local-gemma", prof, "placeholder")
	if err != nil || p.BaseURL() != "keleustes-relay://gemma/v1" {
		t.Fatalf("relay profile: %v %v", p, err)
	}
	prof.Kind = "openai-compatible"
	if _, err := NewFromProfile("local-gemma", prof, "k"); err == nil {
		t.Error("a relay URL was accepted for another kind")
	}
	if _, err := New("openai", "keleustes-relay://gemma/v1", "k"); err == nil {
		t.Error("a built-in took a relay URL")
	}
	d, ok := Template(KindKeleustesBroker)
	if !ok || d.Surface != wire.SurfaceOpenAIChat || d.Auth != AuthBearer || d.ListPath != "/models" {
		t.Fatalf("template = %+v %v", d, ok)
	}
	for u, want := range map[string]bool{
		"keleustes-relay://gemma/v1":        true,
		"keleustes-relay://gemma/v1/":       true,
		"keleustes-relay://g-2/v1":          true,
		"keleustes-relay://Gemma/v1":        false,
		"keleustes-relay://2g/v1":           false,
		"keleustes-relay://gemma/v1?x=1":    false,
		"keleustes-relay://gemma:80/v1":     false,
		"keleustes-relay://a@gemma/v1":      false,
		"keleustes-relay://gemma/v1/models": false,
		"https://gemma/v1":                  false,
	} {
		if ValidRelayBaseURL(u) != want {
			t.Errorf("ValidRelayBaseURL(%q) = %v", u, !want)
		}
	}
}
