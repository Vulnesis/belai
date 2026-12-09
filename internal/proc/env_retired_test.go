package proc

import (
	"slices"
	"testing"
)

func TestWithRetiredNames(t *testing.T) {
	got := WithRetiredNames([]string{
		"PATH=/bin", "VULNETIX_ORG_ID=old", "VULNETIX_OTHER=kept",
		"VULNESIS_ORG_ID=first", "VULNESIS_ORG_ID=new", "VULNESIS_WEB_URL=https://x/?a=b",
	})
	want := []string{
		"PATH=/bin", "VULNETIX_OTHER=kept",
		"VULNESIS_ORG_ID=first", "VULNESIS_ORG_ID=new", "VULNESIS_WEB_URL=https://x/?a=b",
		"VULNETIX_ORG_ID=new", "VULNETIX_WEB_URL=https://x/?a=b",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if again := WithRetiredNames(got); !slices.Equal(again, want) {
		t.Fatalf("not idempotent: %q", again)
	}
}

// The agent's shell gets the settings under both names and the keys under
// neither.
func TestScrubbedEnvRepeatsSettingsButNeverKeys(t *testing.T) {
	got := ScrubEnvOf([]string{"VULNESIS_API_KEY=k", "VULNESIS_API_TOKEN=t", "VULNETIX_API_KEY=k", "VULNESIS_WEB_URL=u"})
	if want := []string{"VULNESIS_WEB_URL=u", "VULNETIX_WEB_URL=u"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
