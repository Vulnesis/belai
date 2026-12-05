package harnessrun

import "testing"

func TestThreadName(t *testing.T) {
	for title, want := range map[string]string{
		"Fix the login redirect": "Fix the login redirect",
		"":                       "kls-0123abcd",
		"-rm":                    "kls-0123abcd",
		"two\nlines":             "kls-0123abcd",
	} {
		if got := threadName(Config{SessionID: "0123abcdef", ThreadName: title}); got != want {
			t.Errorf("%q: %q, want %q", title, got, want)
		}
	}
}
