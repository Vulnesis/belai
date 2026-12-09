package vulnetixcreds

import "testing"

// The names from before the rename to Vulnesis are ignored, not a fallback.
func TestLoadIgnoresRetiredEnvNames(t *testing.T) {
	old := map[string]string{"VULNETIX_API_KEY": "k", "VULNETIX_ORG_ID": "o", "VULNETIX_API_TOKEN": "t"}
	c, err := Load(func(k string) string { return old[k] }, t.TempDir(), t.TempDir(), nil)
	if err == nil && (c.APIKey != "" || c.OrgUUID != "") {
		t.Fatalf("signed in from a retired name: source %s", c.Source)
	}
}
