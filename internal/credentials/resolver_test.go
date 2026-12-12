// nosec GOSEC-G101 -- fixture credentials are fake values

package credentials

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/vulnetixcreds"
)

func TestResolveOrderEnvWins(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("OPENAI_API_KEY", "env-key")
	if err := os.WriteFile(filepath.Join(tmp, "user.json"), []byte(`{"version":1,"providers":{"openai":{"api_key":{"source":"inline","value":"user-key"}}}}`), 0o600); err != nil {
		t.Fatalf("write user file: %v", err)
	}
	r := &Resolver{
		env:      os.Getenv,
		workdir:  filepath.Join(tmp, "proj"),
		userFile: newFileStore(filepath.Join(tmp, "user.json"), false),
		projFile: newFileStore(filepath.Join(tmp, "proj", ".vulnesis", "belai", "credentials.json"), true),
		netrc:    &netrcStore{path: filepath.Join(tmp, ".netrc")},
		keychain: &fakeKeychain{},
	}
	set := r.Resolve("openai")
	if set.Values["api_key"].Source != SourceEnv {
		t.Fatalf("env should win, got %q", set.Values["api_key"].Source)
	}
	if set.Values["api_key"].Reveal() != "env-key" {
		t.Fatalf("value = %q", set.Values["api_key"].Reveal())
	}
}

func TestResolveOrderProjectFileWinsOverUserFile(t *testing.T) {
	tmp := t.TempDir()
	userPath := filepath.Join(tmp, "user.json")
	projPath := filepath.Join(tmp, "proj", ".vulnesis", "belai", "credentials.json")
	if err := os.MkdirAll(filepath.Dir(userPath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(userPath, []byte(`{"version":1,"providers":{"cloudflare-workers-ai":{"account_id":{"source":"inline","value":"user-acct"}}}}`), 0o600); err != nil {
		t.Fatalf("write user file: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(projPath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(projPath, []byte(`{"version":1,"providers":{"cloudflare-workers-ai":{"account_id":{"source":"inline","value":"proj-acct"}}}}`), 0o600); err != nil {
		t.Fatalf("write proj file: %v", err)
	}
	r := &Resolver{
		env:      func(string) string { return "" },
		workdir:  filepath.Join(tmp, "proj"),
		userFile: newFileStore(userPath, false),
		projFile: newFileStore(projPath, true),
		netrc:    &netrcStore{path: filepath.Join(tmp, ".netrc")},
		keychain: &fakeKeychain{},
	}
	set := r.Resolve("cloudflare-workers-ai")
	if set.Values["account_id"].Source != SourceProjectFile {
		t.Fatalf("project file should win, got %q", set.Values["account_id"].Source)
	}
	if set.Values["account_id"].Reveal() != "proj-acct" {
		t.Fatalf("value = %q", set.Values["account_id"].Reveal())
	}
}

func TestResolveOrderUserFileWinsOverNetrc(t *testing.T) {
	tmp := t.TempDir()
	userPath := filepath.Join(tmp, "user.json")
	netrcPath := filepath.Join(tmp, ".netrc")
	if err := os.WriteFile(userPath, []byte(`{"version":1,"providers":{"openai":{"api_key":{"source":"inline","value":"user-key"}}}}`), 0o600); err != nil {
		t.Fatalf("write user file: %v", err)
	}
	if err := os.WriteFile(netrcPath, []byte(`machine api.openai.com password netrc-key`), 0o600); err != nil {
		t.Fatalf("write netrc: %v", err)
	}
	r := &Resolver{
		env:      func(string) string { return "" },
		workdir:  filepath.Join(tmp, "proj"),
		userFile: newFileStore(userPath, false),
		projFile: newFileStore(filepath.Join(tmp, "proj", ".vulnesis", "belai", "credentials.json"), true),
		netrc:    &netrcStore{path: netrcPath},
		keychain: &fakeKeychain{},
	}
	set := r.Resolve("openai")
	if set.Values["api_key"].Source != SourceUserFile {
		t.Fatalf("user file should win, got %q", set.Values["api_key"].Source)
	}
	if set.Values["api_key"].Reveal() != "user-key" {
		t.Fatalf("value = %q", set.Values["api_key"].Reveal())
	}
}

func TestResolveOrderNetrcWinsOverKeychain(t *testing.T) {
	tmp := t.TempDir()
	netrcPath := filepath.Join(tmp, ".netrc")
	if err := os.WriteFile(netrcPath, []byte(`machine api.openai.com password netrc-key`), 0o600); err != nil {
		t.Fatalf("write netrc: %v", err)
	}
	r := &Resolver{
		env:      func(string) string { return "" },
		workdir:  filepath.Join(tmp, "proj"),
		userFile: newFileStore(filepath.Join(tmp, "user.json"), false),
		projFile: newFileStore(filepath.Join(tmp, "proj", ".vulnesis", "belai", "credentials.json"), true),
		netrc:    &netrcStore{path: netrcPath},
		keychain: &fakeKeychain{data: map[string]string{"openai:api_key": "kc-key"}},
	}
	set := r.Resolve("openai")
	if set.Values["api_key"].Source != SourceNetrc {
		t.Fatalf("netrc should win, got %q", set.Values["api_key"].Source)
	}
	if set.Values["api_key"].Reveal() != "netrc-key" {
		t.Fatalf("value = %q", set.Values["api_key"].Reveal())
	}
}

func TestResolveOrderKeychainLast(t *testing.T) {
	tmp := t.TempDir()
	r := &Resolver{
		env:      func(string) string { return "" },
		workdir:  filepath.Join(tmp, "proj"),
		userFile: newFileStore(filepath.Join(tmp, "user.json"), false),
		projFile: newFileStore(filepath.Join(tmp, "proj", ".vulnesis", "belai", "credentials.json"), true),
		netrc:    &netrcStore{path: filepath.Join(tmp, ".netrc")},
		keychain: &fakeKeychain{data: map[string]string{"openai:api_key": "kc-key"}},
	}
	set := r.Resolve("openai")
	if set.Values["api_key"].Source != SourceKeychain {
		t.Fatalf("keychain should win, got %q", set.Values["api_key"].Source)
	}
	if set.Values["api_key"].Reveal() != "kc-key" {
		t.Fatalf("value = %q", set.Values["api_key"].Reveal())
	}
}

func TestResolveIncompleteReportsMissing(t *testing.T) {
	tmp := t.TempDir()
	userPath := filepath.Join(tmp, "user-credentials.json")
	if err := os.MkdirAll(filepath.Dir(userPath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(userPath, []byte(`{"version":1,"providers":{"cloudflare-workers-ai":{"api_key":{"source":"inline","value":"k"}}}}`), 0o600); err != nil {
		t.Fatalf("write user file: %v", err)
	}
	r := &Resolver{
		env:      func(string) string { return "" },
		workdir:  filepath.Join(tmp, "proj"),
		userFile: newFileStore(userPath, false),
		projFile: newFileStore(filepath.Join(tmp, "proj", ".vulnesis", "belai", "credentials.json"), true),
		netrc:    &netrcStore{path: filepath.Join(tmp, "no-netrc")},
		keychain: &fakeKeychain{},
	}
	set := r.Resolve("cloudflare-workers-ai")
	if set.Complete() {
		t.Fatalf("expected incomplete set")
	}
	if len(set.Missing) != 1 || set.Missing[0] != "account_id" {
		t.Fatalf("missing = %v, want [account_id]", set.Missing)
	}
}

func TestKeychainTimeoutTreatedAsUnavailable(t *testing.T) {
	r := &Resolver{
		env:      func(string) string { return "" },
		workdir:  t.TempDir(),
		userFile: newFileStore(filepath.Join(t.TempDir(), "user.json"), false),
		projFile: newFileStore(filepath.Join(t.TempDir(), "proj.json"), true),
		netrc:    &netrcStore{path: filepath.Join(t.TempDir(), "no-netrc")},
		keychain: &fakeKeychain{sleep: 10 * time.Second},
	}
	set := r.Resolve("openai")
	if set.Complete() {
		t.Fatalf("expected incomplete set")
	}
	if len(set.Missing) != 1 || set.Missing[0] != "api_key" {
		t.Fatalf("missing = %v, want [api_key]", set.Missing)
	}
}

func TestRedactScrubsProviderErrorBody(t *testing.T) {
	secret := "sk-abc123"
	body := `{"error":{"message":"invalid key sk-abc123"}}`
	got := Redact(body, []string{secret})
	if got != `{"error":{"message":"invalid key <redacted>"}}` {
		t.Fatalf("redaction failed: %q", got)
	}
}

// countingKeychain records how many times Available is probed.
type countingKeychain struct {
	fakeKeychain
	calls int
}

func (c *countingKeychain) Available() bool {
	c.calls++
	return true
}

func TestKeychainAvailabilityProbedOnce(t *testing.T) {
	kc := &countingKeychain{}
	r := &Resolver{
		env:      func(string) string { return "" },
		workdir:  t.TempDir(),
		userFile: newFileStore(filepath.Join(t.TempDir(), "user.json"), false),
		projFile: newFileStore(filepath.Join(t.TempDir(), "proj.json"), true),
		netrc:    &netrcStore{path: filepath.Join(t.TempDir(), "no-netrc")},
		keychain: kc,
	}
	// Resolve, Lookup and Backends all touch the keychain path.
	_ = r.Resolve("openai")
	_, _, _ = r.Lookup("anthropic", "api_key")
	_ = r.Backends()

	if kc.calls != 1 {
		t.Fatalf("keychain.Available called %d times, want 1", kc.calls)
	}
}

func TestFirewallStateOffStillAvailable(t *testing.T) {
	r := &Resolver{
		env:              func(string) string { return "" },
		settings:         config.Settings{},
		vulnetixKeychain: &fakeKeychain{},
		keychain:         &fakeKeychain{},
	}
	// Pre-seed a valid credential so availability comes down to the
	// provider slug, not the credential load.
	r.vulnetixCredOnce.Do(func() {})
	r.vulnetixCred = vulnetixcreds.Credential{OrgUUID: "org-123", APIKey: "vk"}
	st := r.FirewallState("anthropic")
	if st.Reason != "" {
		t.Fatalf("expected available with firewall off, got %q", st.Reason)
	}
	if !st.Routable || !st.HasCred || st.Route.BaseURL == "" {
		t.Fatalf("state = %+v", st)
	}
	if _, ok := r.Firewall("anthropic"); ok {
		t.Fatal("Firewall() must stay off when settings flag is false")
	}
}

func TestFirewallStateUnroutableProviderNamesSet(t *testing.T) {
	r := &Resolver{
		env:              func(string) string { return "" },
		settings:         config.Settings{},
		vulnetixKeychain: &fakeKeychain{},
		keychain:         &fakeKeychain{},
	}
	r.vulnetixCredOnce.Do(func() {})
	r.vulnetixCred = vulnetixcreds.Credential{OrgUUID: "org", APIKey: "k"}
	st := r.FirewallState("cloudflare-ai-gateway")
	if st.Reason == "" {
		t.Fatal("expected reason for unroutable provider")
	}
	want := "cloudflare-ai-gateway"
	if strings.Contains(st.Reason, want) && strings.Contains(st.Reason, "routable providers:") {
		// good
	} else {
		t.Fatalf("reason = %q", st.Reason)
	}
}

func TestFirewallEnabledOverrideFlipsWithoutRebuild(t *testing.T) {
	r := &Resolver{
		env:              func(string) string { return "" },
		settings:         config.Settings{},
		vulnetixKeychain: &fakeKeychain{},
		keychain:         &fakeKeychain{},
	}
	r.vulnetixCredOnce.Do(func() {})
	r.vulnetixCred = vulnetixcreds.Credential{OrgUUID: "org", APIKey: "k"}
	on := true
	r.SetFirewallEnabled(&on)
	if _, ok := r.Firewall("anthropic"); !ok {
		t.Fatal("override on should enable firewall")
	}
	off := false
	r.SetFirewallEnabled(&off)
	if _, ok := r.Firewall("anthropic"); ok {
		t.Fatal("override off should disable firewall")
	}
}

// A provider whose key could not be stored on the gateway is not routed: the
// gateway would refuse it with provider_key_missing.
func TestFirewallKeyErrorKeepsProviderDirect(t *testing.T) {
	on := true
	r := &Resolver{
		env:                     func(string) string { return "" },
		vulnetixKeychain:        &fakeKeychain{},
		keychain:                &fakeKeychain{},
		firewallEnabledOverride: &on,
	}
	r.vulnetixCredOnce.Do(func() {})
	r.vulnetixCred = vulnetixcreds.Credential{OrgUUID: "org", APIKey: "k"}
	if _, ok := r.Firewall("openai"); !ok {
		t.Fatal("expected openai routed")
	}
	r.SetFirewallKeyError("openai", errors.New("HTTP 403"))
	if _, ok := r.Firewall("openai"); ok {
		t.Fatal("routed a provider the gateway has no key for")
	}
	if st := r.FirewallState("openai"); !st.HasCred || !strings.Contains(st.Reason, "no openai key") {
		t.Fatalf("state = %+v", st)
	}
	if _, ok := r.Firewall("anthropic"); !ok {
		t.Fatal("another provider was affected")
	}
	r.SetFirewallKeyError("openai", nil)
	if _, ok := r.Firewall("openai"); !ok {
		t.Fatal("a successful sync did not restore routing")
	}
}

func TestReplaceRewritesOnlyTheHoldingBackend(t *testing.T) {
	tmp := t.TempDir()
	kc := &fakeKeychain{data: map[string]string{"kiro:login": "old"}}
	env := map[string]string{}
	r := &Resolver{
		env:      func(k string) string { return env[k] },
		workdir:  filepath.Join(tmp, "proj"),
		userFile: newFileStore(filepath.Join(tmp, "user.json"), false),
		projFile: newFileStore(filepath.Join(tmp, "proj", ".vulnesis", "belai", "credentials.json"), true),
		netrc:    &netrcStore{path: filepath.Join(tmp, ".netrc")},
		keychain: kc,
	}
	if err := r.Replace("kiro", "login", "stale", "new"); err == nil {
		t.Fatal("replaced a value that had changed")
	}
	if err := r.Replace("kiro", "login", "old", "new"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if kc.data["kiro:login"] != "new" {
		t.Fatalf("keychain = %q", kc.data["kiro:login"])
	}
	env["KIRO_LOGIN"] = "from-env"
	if err := r.Replace("kiro", "login", "from-env", "x"); err == nil {
		t.Fatal("rewrote an environment value")
	}
}

// A custom firewall's key comes from the environment, the user file or the
// keychain, never the repo-visible project credentials file.
func TestFirewallCustomInstanceSecret(t *testing.T) {
	on := true
	dir := t.TempDir()
	settings := config.Settings{Firewall: &config.FirewallSettings{
		Enabled: &on, Active: "corp",
		Instances: map[string]config.FirewallInstance{
			"corp": {Adapter: "custom", URL: "https://gw.example/v1", Mode: "header", Header: "X-Gw-Key"},
		},
	}}
	env := map[string]string{}
	r := &Resolver{
		env:              func(k string) string { return env[k] },
		settings:         settings,
		userFile:         newFileStore(filepath.Join(dir, "user.json"), false),
		projFile:         newFileStore(filepath.Join(dir, "proj.json"), true),
		vulnetixKeychain: &fakeKeychain{},
		keychain:         &fakeKeychain{},
	}
	if err := r.projFile.write(config.FirewallCredentialName("corp"), "api_key", "from-repo"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Firewall("openai"); ok {
		t.Fatal("routed with a key from the project credentials file")
	}
	if st := r.FirewallState("openai"); !strings.Contains(st.Reason, "no key") {
		t.Fatalf("reason = %q", st.Reason)
	}
	env["BELAI_FIREWALL_CORP_API_KEY"] = "envkey"
	route, ok := r.Firewall("openai")
	if !ok || route.KeyHeader != "X-Gw-Key" || route.KeyValue != "envkey" || route.BaseURL != "https://gw.example/v1" {
		t.Fatalf("route = %+v ok=%v", route, ok)
	}
	delete(env, "BELAI_FIREWALL_CORP_API_KEY")
	if err := r.userFile.write(config.FirewallCredentialName("corp"), "api_key", "filekey"); err != nil {
		t.Fatal(err)
	}
	if route, ok := r.Firewall("openai"); !ok || route.KeyValue != "filekey" {
		t.Fatalf("route = %+v ok=%v", route, ok)
	}
	// Kiro is never routed, whatever the firewall.
	if _, ok := r.Firewall("kiro"); ok {
		t.Fatal("kiro routed through a firewall")
	}
	// Decision providers are never routed either: a firewall key must not
	// ride on a decision request.
	for _, name := range []string{"typesafe", "decision-local", "strands-decider"} {
		if _, ok := r.Firewall(name); ok {
			t.Fatalf("%s routed through a firewall", name)
		}
	}
}
