package main

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/credentials"
	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/harnessrun"
)

func TestHostGrantHandsOnlyProfileVariables(t *testing.T) {
	g := &hostGrant{secrets: []credentials.GrantedSecret{
		{Provider: "anthropic", Env: "ANTHROPIC_API_KEY", Value: "sk-ant"},
		{Provider: "openai", Env: "OPENAI_API_KEY", Value: "sk-oai"},
	}}
	l := &harness.Launch{GrantEnv: []string{"ANTHROPIC_API_KEY"}}
	h, err := harnessrun.HandOff(harnessrun.KeysHandoff, g, l, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.Env, []string{"ANTHROPIC_API_KEY=sk-ant"}) || !slices.Equal(h.Dropped, []string{"OPENAI_API_KEY"}) || h.GrantID != "host" {
		t.Fatalf("got env %d entries, names %v, dropped %v", len(h.Env), h.Names, h.Dropped)
	}
	g.Drop()
	if len(g.Secrets(time.Now())) != 0 {
		t.Fatal("a dropped grant still answers")
	}
}

func TestWebHarnessGrantModes(t *testing.T) {
	l := &harness.Launch{GrantEnv: []string{"ANTHROPIC_API_KEY"}}
	opened := 0
	fail := func() (*credentials.Resolver, error) { opened++; return nil, errors.New("no store") }
	for _, mode := range []string{"", harnessrun.KeysOwnLogin, harnessrun.KeysAlways} {
		if g := webHarnessGrant(mode, l, fail); g != nil {
			t.Errorf("mode %q got a grant", mode)
		}
	}
	if opened != 0 {
		t.Fatal("the credential store was opened without a handoff")
	}
	if g := webHarnessGrant(harnessrun.KeysHandoff, &harness.Launch{}, fail); g != nil || opened != 0 {
		t.Fatal("a profile with no grant_env read the store")
	}
	if g := webHarnessGrant(harnessrun.KeysHandoff, l, fail); g != nil || opened != 1 {
		t.Fatal("a store that cannot be opened hands nothing")
	}
}
