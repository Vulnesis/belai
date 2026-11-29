package version

import (
	"strings"
	"testing"
)

func TestUserAgent(t *testing.T) {
	ua := UserAgent()
	if !strings.Contains(ua, "belai/") {
		t.Fatalf("UserAgent = %q", ua)
	}
	if !strings.Contains(ua, "github.com/Vulnesis/belai") {
		t.Fatalf("UserAgent = %q", ua)
	}
}

func TestRetiredLine(t *testing.T) {
	for _, c := range []struct {
		major, minor int
		want         bool
	}{
		{0, 176, true}, {0, 100, true}, {0, 99, false}, {0, 0, false}, {0, 1, false}, {1, 150, false},
	} {
		if got := Retired(c.major, c.minor); got != c.want {
			t.Errorf("Retired(%d, %d) = %v, want %v", c.major, c.minor, got, c.want)
		}
	}
	if LineCompare(0, 176, 0, 0) != -1 || LineCompare(0, 0, 0, 176) != 1 {
		t.Error("the retired line must rank below the new one")
	}
	if LineCompare(0, 1, 0, 0) != 0 || LineCompare(0, 176, 0, 100) != 0 {
		t.Error("two versions of one line must be left to semver")
	}
}
