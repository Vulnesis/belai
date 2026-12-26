package sessionsync

import (
	"testing"

	"github.com/vulnesis/belai/internal/brand"
)

// TestBrandOriginAndAllowlist: the default console origin and the credential
// allowlist are vulnes.is under both names, and a former origin is mapped.
func TestBrandOriginAndAllowlist(t *testing.T) {
	t.Cleanup(brand.Reset)
	for _, b := range []brand.Brand{brand.Vulnetix, brand.Vulnesis} {
		brand.Set(b)
		for in, want := range map[string]string{
			"":                          "https://www.vulnes.is",
			"https://www.vulnetix.com/": "https://www.vulnes.is",
			"https://console.example":   "https://console.example",
		} {
			if got := BaseURL(in); got != want+apiPath {
				t.Errorf("%v: BaseURL(%q) = %q", b, in, got)
			}
		}
		for u, want := range map[string]bool{
			"https://www.vulnes.is":    true,
			"https://vulnes.is":        true,
			"https://www.vulnetix.com": false,
			"https://vulnetix.app":     false,
			"https://notvulnes.is":     false,
			"http://www.vulnes.is":     false,
		} {
			if got := AllowedOrigin(u); got != want {
				t.Errorf("%v: AllowedOrigin(%q) = %v", b, u, got)
			}
		}
	}
}
