package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/modelhealth"
)

// freshHealth gives a test its own model-health registry.
func freshHealth(t *testing.T) *modelhealth.Registry {
	t.Helper()
	old := modelhealth.Default
	r := modelhealth.New()
	r.Notify = func(string) {}
	modelhealth.Default = r
	t.Cleanup(func() { modelhealth.Default = old })
	return r
}

// modelServer answers OpenAI chat requests per model: fail maps a model to
// the status and body it fails with, delay to how long it waits first.
type modelServer struct {
	mu    sync.Mutex
	hits  map[string]int
	fail  map[string][2]string
	delay map[string]time.Duration
}

func (m *modelServer) count(model string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hits[model]
}

func (m *modelServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	m.mu.Lock()
	m.hits[req.Model]++
	f, failing := m.fail[req.Model]
	d := m.delay[req.Model]
	m.mu.Unlock()
	if d > 0 {
		select {
		case <-time.After(d):
		case <-r.Context().Done():
			return
		}
	}
	if failing {
		var code int
		fmt.Sscan(f[0], &code)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"error":{"message":%q}}`, f[1])
		return
	}
	if req.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": "from " + req.Model}}}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, "from "+req.Model)
}

func newModelServer(t *testing.T, fail map[string][2]string, delay map[string]time.Duration) (*modelServer, *httptest.Server) {
	t.Helper()
	m := &modelServer{hits: map[string]int{}, fail: fail, delay: delay}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	return m, srv
}

func fallbackCfg(url string, models ...string) Config {
	cfg := Config{Provider: "openai", BaseURL: url, APIKey: "sk", Model: models[0]}
	for _, m := range models[1:] {
		f := cfg
		f.Model = m
		cfg.Fallbacks = append(cfg.Fallbacks, f)
	}
	return cfg
}

func ask(t *testing.T, cfg Config, srv *httptest.Server) (string, error) {
	t.Helper()
	a, err := SendTurns(context.Background(), cfg, "", []Turn{{Role: "user", Content: "hi"}}, srv.Client())
	return a.Text, err
}

func TestFallbackRateLimitFailsOverAndCools(t *testing.T) {
	freshHealth(t)
	m, srv := newModelServer(t, map[string][2]string{"a": {"429", "Rate limit exceeded: free-models-per-min"}}, nil)
	cfg := fallbackCfg(srv.URL, "a", "b", "c")
	for i := 0; i < 2; i++ {
		out, err := ask(t, cfg, srv)
		if err != nil || out != "from b" {
			t.Fatalf("call %d = %q, %v; want the first fallback", i, out, err)
		}
	}
	if n := m.count("a"); n != 1 {
		t.Fatalf("a rate-limited model is cooled, not asked again at once: %d hits", n)
	}
}

func TestFallbackAuthFailureDisables(t *testing.T) {
	reg := freshHealth(t)
	m, srv := newModelServer(t, map[string][2]string{"a": {"401", "No auth credentials found"}}, nil)
	cfg := fallbackCfg(srv.URL, "a", "b")
	for i := 0; i < 3; i++ {
		if out, err := ask(t, cfg, srv); err != nil || out != "from b" {
			t.Fatalf("call %d = %q, %v", i, out, err)
		}
	}
	if n := m.count("a"); n != 1 {
		t.Fatalf("a refused model is left out until restart: %d hits", n)
	}
	if _, ok := reg.Disabled(modelhealth.Key("openai", "a")); !ok {
		t.Fatal("a is not disabled")
	}
}

func TestFallbackModelGoneDisables(t *testing.T) {
	freshHealth(t)
	m, srv := newModelServer(t, map[string][2]string{"a": {"404", "No endpoints found for a"}}, nil)
	cfg := fallbackCfg(srv.URL, "a", "b")
	for i := 0; i < 2; i++ {
		if out, err := ask(t, cfg, srv); err != nil || out != "from b" {
			t.Fatalf("call %d = %q, %v", i, out, err)
		}
	}
	if n := m.count("a"); n != 1 {
		t.Fatalf("a model that is gone is left out: %d hits", n)
	}
}

func TestFallbackAllDisabledReportsIt(t *testing.T) {
	freshHealth(t)
	_, srv := newModelServer(t, map[string][2]string{"a": {"401", "bad key"}, "b": {"403", "forbidden"}}, nil)
	cfg := fallbackCfg(srv.URL, "a", "b")
	if _, err := ask(t, cfg, srv); err == nil {
		t.Fatal("want the last model's error")
	}
	if _, err := ask(t, cfg, srv); !errors.Is(err, modelhealth.ErrAllDisabled) {
		t.Fatalf("err = %v, want ErrAllDisabled", err)
	}
}

func TestFallbackOutOfCreditHaltsEveryCall(t *testing.T) {
	freshHealth(t)
	m, srv := newModelServer(t, map[string][2]string{"a": {"402", "Insufficient credits"}}, nil)
	cfg := fallbackCfg(srv.URL, "a", "b")
	if _, err := ask(t, cfg, srv); !errors.Is(err, modelhealth.ErrOutOfCredit) {
		t.Fatalf("err = %v, want ErrOutOfCredit", err)
	}
	other := fallbackCfg(srv.URL, "c", "b")
	if _, err := ask(t, other, srv); !errors.Is(err, modelhealth.ErrOutOfCredit) {
		t.Fatalf("a later call on another tier = %v, want ErrOutOfCredit", err)
	}
	if m.count("b") != 0 || m.count("c") != 0 {
		t.Fatalf("nothing is asked after the credit stop: b=%d c=%d", m.count("b"), m.count("c"))
	}
}

func TestFallbackLatencyThresholdMovesOn(t *testing.T) {
	freshHealth(t)
	_, srv := newModelServer(t, nil, map[string]time.Duration{"a": 2 * time.Second})
	cfg := fallbackCfg(srv.URL, "a", "b")
	cfg.FallbackLatency = 100 * time.Millisecond
	start := time.Now()
	out, err := ask(t, cfg, srv)
	if err != nil || out != "from b" {
		t.Fatalf("= %q, %v; want the fallback after the threshold", out, err)
	}
	if time.Since(start) > 1500*time.Millisecond {
		t.Fatalf("the threshold did not cut the slow model off: %s", time.Since(start))
	}
}

func TestLoneModelKeepsItsErrorAndIsNotDisabled(t *testing.T) {
	reg := freshHealth(t)
	m, srv := newModelServer(t, map[string][2]string{"a": {"401", "bad key"}}, nil)
	cfg := fallbackCfg(srv.URL, "a")
	for i := 0; i < 2; i++ {
		if _, err := ask(t, cfg, srv); err == nil || errors.Is(err, modelhealth.ErrAllDisabled) {
			t.Fatalf("call %d err = %v, want the provider's own error", i, err)
		}
	}
	if m.count("a") != 2 {
		t.Fatalf("a model with no fallbacks is asked every time: %d", m.count("a"))
	}
	if _, ok := reg.Disabled(modelhealth.Key("openai", "a")); ok {
		t.Fatal("a lone model was disabled")
	}
}

func TestStreamFailsOverToFallback(t *testing.T) {
	freshHealth(t)
	_, srv := newModelServer(t, map[string][2]string{"a": {"503", "upstream error"}}, nil)
	cfg := fallbackCfg(srv.URL, "a", "b")
	ch, err := Stream(context.Background(), cfg, []Turn{{Role: "user", Content: "hi"}}, srv.Client())
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var out strings.Builder
	for c := range ch {
		if c.Err != nil {
			t.Fatalf("stream error: %v", c.Err)
		}
		if c.Done {
			break
		}
		out.WriteString(c.Text)
	}
	if out.String() != "from b" {
		t.Fatalf("streamed %q, want the fallback", out.String())
	}
}
