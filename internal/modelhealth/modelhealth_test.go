package modelhealth

import (
	"errors"
	"testing"
	"time"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		msg       string
		cancelled bool
		want      Action
	}{
		{"402 halts", 402, "payment required", false, Halt},
		{"credit text halts", 400, "Insufficient credits. Add more using https://openrouter.ai/settings/credits", false, Halt},
		{"no credits remaining halts", 429, "no credits remaining", false, Halt},
		{"401 disables", 401, "No auth credentials found", false, Disable},
		{"403 disables", 403, "forbidden", false, Disable},
		{"404 disables", 404, "not found", false, Disable},
		{"410 deprecated disables", 410, "Model has been deprecated", false, Disable},
		{"model gone text disables", 400, "qwen/foo is not a valid model ID", false, Disable},
		{"no endpoints disables", 404, "No endpoints found for nvidia/x:free", false, Disable},
		{"429 moves on", 429, "Rate limit exceeded: free-models-per-min", false, Next},
		{"503 moves on", 503, "upstream error", false, Next},
		{"timeout moves on", 0, "i/o timeout", false, Next},
		{"other 400 is forgiven", 400, "tool_choice is not supported", false, Next},
		{"overflow returns", 400, "This model's maximum context length is 8192 tokens", false, Return},
		{"cancel returns", 429, "rate limit", true, Return},
	}
	for _, tc := range cases {
		if got := Classify(tc.status, tc.msg, tc.cancelled); got != tc.want {
			t.Errorf("%s: Classify(%d, %q) = %v, want %v", tc.name, tc.status, tc.msg, got, tc.want)
		}
	}
}

func TestRegistryOrdersCoolsDisablesAndHalts(t *testing.T) {
	r := New()
	now := time.Unix(1000, 0)
	r.now = func() time.Time { return now }
	var lines []string
	r.Notify = func(l string) { lines = append(lines, l) }
	keys := []string{"p/a", "p/b", "p/c"}

	r.Record("p/a", Next, 30*time.Second, "429")
	if got := r.Order(keys); got[0] != "p/b" || got[2] != "p/a" {
		t.Fatalf("a cooling model goes last: %v", got)
	}
	now = now.Add(31 * time.Second)
	if got := r.Order(keys); got[0] != "p/a" {
		t.Fatalf("a model whose cooldown ended comes back first: %v", got)
	}

	r.Record("p/b", Disable, 0, "401")
	if got := r.Order(keys); len(got) != 2 || got[1] != "p/c" {
		t.Fatalf("a disabled model is left out: %v", got)
	}
	if why, ok := r.Disabled("p/b"); !ok || why != "401" {
		t.Fatalf("Disabled = %q, %v", why, ok)
	}

	if r.Halted() != nil {
		t.Fatal("halted before any credit failure")
	}
	r.Record("p/c", Halt, 0, "no credits")
	if err := r.Halted(); !errors.Is(err, ErrOutOfCredit) {
		t.Fatalf("Halted = %v", err)
	}
	if len(lines) != 3 {
		t.Fatalf("notices = %v", lines)
	}
}
