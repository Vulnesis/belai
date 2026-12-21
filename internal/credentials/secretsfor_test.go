package credentials

import (
	"testing"
)

func TestSecretsFor(t *testing.T) {
	r := newBareResolver(t.TempDir(), map[string]string{}, &fakeKeychain{data: map[string]string{}, broken: true})
	if got := r.SecretsFor([]string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY"}); len(got) != 0 {
		t.Fatalf("an empty store answered: %v", got)
	}
	if err := r.Store("anthropic", "api_key", "sk-ant-test", SourceUserFile); err != nil {
		t.Fatal(err)
	}
	if err := r.Store("openai", "api_key", "sk-oai-test", SourceUserFile); err != nil {
		t.Fatal(err)
	}
	got := r.SecretsFor([]string{"ANTHROPIC_API_KEY"})
	if len(got) != 1 || got[0].Provider != "anthropic" || got[0].Env != "ANTHROPIC_API_KEY" || got[0].Value != "sk-ant-test" {
		t.Fatalf("got %v", got)
	}
	// A variable no provider's secret field reads is never answered.
	if got := r.SecretsFor([]string{"ANTHROPIC_BASE_URL", "CURSOR_API_KEY"}); len(got) != 0 {
		t.Fatalf("answered a variable that is not a provider key: %v", got)
	}
	both := r.SecretsFor([]string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY"})
	if len(both) != 2 {
		t.Fatalf("got %v", both)
	}
	// One variable is answered once.
	seen := map[string]int{}
	for _, s := range both {
		seen[s.Env]++
	}
	for env, n := range seen {
		if n != 1 {
			t.Errorf("%s answered %d times", env, n)
		}
	}
}
