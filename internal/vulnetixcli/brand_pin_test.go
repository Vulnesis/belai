package vulnetixcli

import (
	"os"
	"testing"

	"github.com/vulnesis/belai/internal/brand"
)

// These tests assert Vulnetix URLs. Vulnesis is the default brand
// (internal/brand covers it); pin Vulnetix before anything reads the brand.
func TestMain(m *testing.M) {
	os.Setenv("VULNESIS_BRAND", "vulnetix")
	brand.Set(brand.Vulnetix)
	os.Exit(m.Run())
}
