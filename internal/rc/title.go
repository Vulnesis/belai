package rc

import (
	"os"
	"strings"

	"github.com/vulnesis/belai/internal/harness"
)

// TitleEnv carries a Keleustes dispatch's session title (Dispatch.title) to
// the rc-session or rc-harness child. The title is drawn from the prompt, so
// it stays out of argv, which other users can read in the process list. The
// child reads it once and unsets it, so its tools never inherit it.
const TitleEnv = "BELAI_RC_TITLE"

// CleanTitle returns title when it fits harness.ThreadNameShape (the shape a
// harness name flag takes, which Keleustes draws titles to), else "".
func CleanTitle(title string) string {
	if harness.ThreadNameShape.MatchString(title) {
		return title
	}
	return ""
}

// withTitle returns env without any inherited TitleEnv, plus title when it is
// one CleanTitle keeps.
func withTitle(env []string, title string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, TitleEnv+"=") {
			out = append(out, kv)
		}
	}
	if t := CleanTitle(title); t != "" {
		out = append(out, TitleEnv+"="+t)
	}
	return out
}

// TakeTitle reads and unsets TitleEnv in a child, returning the title only
// when it fits.
func TakeTitle() string {
	t := os.Getenv(TitleEnv)
	_ = os.Unsetenv(TitleEnv)
	return CleanTitle(t)
}
