package main

import (
	"testing"

	"github.com/vulnesis/belai/internal/config"
)

func TestHeadlessModelFollowsTheSettings(t *testing.T) {
	s := config.Settings{Provider: "cloudflare-ai-gateway", Model: "@cf/zai-org/glm-5.3"}
	noState := func() (config.State, error) { return config.State{}, nil }
	cases := []struct {
		name, flagProvider, flagModel, wantProvider, wantModel string
	}{
		{"no flags take the settings", "", "", "cloudflare-ai-gateway", "@cf/zai-org/glm-5.3"},
		{"both flags win", "openai", "gpt-5", "openai", "gpt-5"},
		{"a model alone stays on the configured provider", "", "@cf/openai/gpt-oss-120b", "cloudflare-ai-gateway", "@cf/openai/gpt-oss-120b"},
		{"a provider alone keeps its own default model", "anthropic", "", "anthropic", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, m := headlessModel(tc.flagProvider, tc.flagModel, s, noState)
			if p != tc.wantProvider || m != tc.wantModel {
				t.Fatalf("headlessModel(%q, %q) = %q, %q; want %q, %q", tc.flagProvider, tc.flagModel, p, m, tc.wantProvider, tc.wantModel)
			}
		})
	}
}
