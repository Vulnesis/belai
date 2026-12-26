package vulnid

import (
	"testing"

	"github.com/vulnesis/belai/internal/brand"
)

// TestURLUnderBothBrands: the console link is on vulnes.is whatever name Belai
// shows.
func TestURLUnderBothBrands(t *testing.T) {
	t.Cleanup(brand.Reset)
	for _, b := range []brand.Brand{brand.Vulnetix, brand.Vulnesis} {
		brand.Set(b)
		if got := URL("CVE-2021-44228"); got != "https://www.vulnes.is/vuln/CVE-2021-44228" {
			t.Fatalf("%v URL = %q", b, got)
		}
	}
	if !IsRemediation(URL("CVE-2021-44228")) {
		t.Fatal("a console link should still name its identifier")
	}
}
