// nosec GOSEC-G304,GOSEC-G703 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built; test paths are built under t.TempDir or the test fixture home

package decisionserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/decisions"
	"github.com/vulnesis/belai/internal/localinfer"
	"github.com/vulnesis/belai/internal/testenv"
)

// TestMain doubles the test binary as a fake llama-server serving /health
// and /v1/models with the alias it was given.
func TestMain(m *testing.M) {
	if os.Getenv("DECISIONSERVER_FAKE") == "1" {
		for _, a := range os.Args[1:] {
			if a == "--version" {
				fmt.Printf("version: 0.4.1 (build %s, commit abc)\n", os.Getenv("DECISIONSERVER_BUILD"))
				return
			}
		}
		port, alias := "0", ""
		for i, a := range os.Args {
			switch a {
			case "--port":
				port = os.Args[i+1]
			case "--alias":
				alias = os.Args[i+1]
			}
		}
		if f := os.Getenv("DECISIONSERVER_LAUNCHES"); f != "" {
			fh, _ := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			_, _ = fh.WriteString("x")
			_ = fh.Close()
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {})
		mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"data":[{"id":%q}]}`, alias)
		})
		_ = http.ListenAndServe("127.0.0.1:"+port, mux)
		return
	}
	os.Exit(m.Run())
}

func testModel() decisions.LocalModel {
	m, _ := decisions.LocalModelByID("decider-4b")
	return m
}

func modelServer(t *testing.T, alias string) (*httptest.Server, int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprintf(w, `{"data":[{"id":%q}]}`, alias)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	return srv, port
}

func TestEnsureReusesServerWithMatchingAlias(t *testing.T) {
	testenv.Isolate(t)
	m := testModel()
	_, port := modelServer(t, m.Alias)
	writeState(state{Port: port, Alias: m.Alias})
	h, err := Ensure(context.Background(), m, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if h.Owned || h.Port != port {
		t.Fatalf("handle %+v; a reused server must not be owned", h)
	}
	h.Stop() // no-op on a borrowed server
	if BaseURL() != rootURL(port) {
		t.Fatalf("BaseURL %s", BaseURL())
	}
}

func TestEnsureIgnoresForeignServerAndNeedsWeights(t *testing.T) {
	testenv.Isolate(t)
	m := testModel()
	_, port := modelServer(t, "someone-elses-model")
	writeState(state{Port: port, Alias: m.Alias})
	if _, err := Ensure(context.Background(), m, Options{}); !errors.Is(err, ErrWeightsMissing) {
		t.Fatalf("err = %v, want ErrWeightsMissing (never a download)", err)
	}
}

func fakeLlamaOnPath(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell wrapper")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nexec " + strconv.Quote(os.Args[0]) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "llama-server"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DECISIONSERVER_FAKE", "1")
	// The fake is this race-built test binary: its --version can pass the
	// production 5s bound under a full `just check`.
	old := localinfer.VersionTimeout
	localinfer.VersionTimeout = time.Minute
	t.Cleanup(func() { localinfer.VersionTimeout = old })
	launches := filepath.Join(t.TempDir(), "launches")
	t.Setenv("DECISIONSERVER_LAUNCHES", launches)
	return launches
}

func TestEnsureLaunchesOnceAcrossRacingCallers(t *testing.T) {
	testenv.Isolate(t)
	launches := fakeLlamaOnPath(t)
	m := testModel()
	gguf := filepath.Join(t.TempDir(), m.File)
	_ = os.WriteFile(gguf, []byte("gguf"), 0o644)

	var wg sync.WaitGroup
	var owned atomic.Int32
	handles := make([]*Handle, 3)
	for i := range handles {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h, err := Ensure(context.Background(), m, Options{ModelPath: gguf, Deadline: 20 * time.Second})
			if err != nil {
				t.Errorf("ensure %d: %v", i, err)
				return
			}
			if h.Owned {
				owned.Add(1)
			}
			handles[i] = h
		}(i)
	}
	wg.Wait()
	for _, h := range handles {
		defer h.Stop()
	}
	b, _ := os.ReadFile(launches)
	if len(b) != 1 || owned.Load() != 1 {
		t.Fatalf("launched %d times, %d owners; want exactly one", len(b), owned.Load())
	}
	if !Serving(context.Background(), nil, handles[0].BaseURL, m.Alias) {
		t.Fatal("launched server is not serving the alias")
	}
}

func TestEnsureWithoutBinary(t *testing.T) {
	testenv.Isolate(t)
	t.Setenv("PATH", t.TempDir())
	m := testModel()
	gguf := filepath.Join(t.TempDir(), m.File)
	_ = os.WriteFile(gguf, []byte("gguf"), 0o644)
	if _, err := Ensure(context.Background(), m, Options{ModelPath: gguf}); !errors.Is(err, ErrNoBinary) {
		t.Fatalf("err = %v, want ErrNoBinary", err)
	}
}

func TestSupervisorRecoverIsRateLimited(t *testing.T) {
	testenv.Isolate(t)
	s := &Supervisor{Model: testModel()}
	s.Recover()
	first := s.last
	s.Recover()
	if s.last != first {
		t.Fatal("a second Recover inside the window must not start another attempt")
	}
}

// Clef needs llama.cpp build 11371: an older server is refused before any
// launch, with the build in the reason; a new enough one starts with the whole
// context as one batch.
func TestEnsureRefusesAnOldBuildForClef(t *testing.T) {
	testenv.Isolate(t)
	launches := fakeLlamaOnPath(t)
	m, _ := decisions.LocalModelByID("clef-flash")
	weights := filepath.Join(t.TempDir(), "clef.gguf")
	if err := os.WriteFile(weights, []byte("gguf"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DECISIONSERVER_BUILD", "10964")
	_, err := Ensure(context.Background(), m, Options{ModelPath: weights, Deadline: 10 * time.Second})
	if err == nil || !errors.Is(err, ErrUpgrade) || !strings.Contains(err.Error(), "10964") || !strings.Contains(Describe(err), "11371") {
		t.Fatalf("err = %v (%s)", err, Describe(err))
	}
	if b, _ := os.ReadFile(launches); len(b) != 0 {
		t.Fatal("an old build was launched")
	}
	t.Setenv("DECISIONSERVER_BUILD", "11371")
	h, err := Ensure(context.Background(), m, Options{ModelPath: weights, Deadline: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	h.Stop()
}

// A server that answers only /v1/systemone may list no models; /props still
// names its alias.
func TestServingReadsTheAliasFromProps(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
		case "/props":
			_, _ = w.Write([]byte(`{"model_alias":"belai-clef-flash"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	if !Serving(context.Background(), srv.Client(), srv.URL, "belai-clef-flash") || Serving(context.Background(), srv.Client(), srv.URL, "belai-decider-4b") {
		t.Fatal("props alias not honoured, or a foreign alias accepted")
	}
}

// TestReadStateRejectsInvalidPort covers the validation branch in readState.
func TestReadStateRejectsInvalidPort(t *testing.T) {
	testenv.Isolate(t)
	dir, _ := RunDir()
	dir2, _ := RunDir()
	_ = dir2
	if dir == "" {
		t.Skip("no run dir")
	}
	_ = os.MkdirAll(dir, 0o700)
	path := filepath.Join(dir, "decision-server.json")
	_ = os.WriteFile(path, []byte(`{"port":0,"alias":"x"}`), 0o600)
	if s, ok := readState(); ok {
		t.Fatalf("expected readState to reject port 0, got %+v", s)
	}
	_ = os.WriteFile(path, []byte(`not json`), 0o600)
	if _, ok := readState(); ok {
		t.Fatal("expected readState to reject invalid JSON")
	}
}

// TestDescribe returns the harness-composed strings for known errors.
func TestDescribe(t *testing.T) {
	if got := Describe(ErrWeightsMissing); !strings.Contains(got, "not downloaded") {
		t.Fatalf("ErrWeightsMissing = %q", got)
	}
	if got := Describe(ErrNoBinary); !strings.Contains(got, "not installed") {
		t.Fatalf("ErrNoBinary = %q", got)
	}
	if got := Describe(ErrUpgrade); !strings.Contains(got, "too old") {
		t.Fatalf("ErrUpgrade = %q", got)
	}
	if got := Describe(errors.New("multi\nline")); !strings.Contains(got, "unavailable") {
		t.Fatalf("generic = %q", got)
	}
}

// TestSharedReturnsMemoizedSupervisor confirms Shared returns the same instance.
func TestSharedReturnsMemoizedSupervisor(t *testing.T) {
	m := testModel()
	a := Shared(m)
	b := Shared(m)
	if a != b {
		t.Fatal("Shared should return the same supervisor")
	}
	if a.Opts.NGL != -1 {
		t.Fatalf("default NGL = %d, want -1", a.Opts.NGL)
	}
}

// TestSupervisorAdoptAndStop verifies Supervisor.Adopt stores/Stop clears.
func TestSupervisorAdoptAndStop(t *testing.T) {
	m := testModel()
	s := Shared(m)
	called := false
	h := &Handle{BaseURL: "http://127.0.0.1:1", stop: func() error { called = true; return nil }, Owned: true}
	s.Adopt(h)
	if s.Handle() != h {
		t.Fatal("Adopt did not store the handle")
	}
	s.Stop()
	if !called {
		t.Fatal("Stop did not call handle stop")
	}
}
