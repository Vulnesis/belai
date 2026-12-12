// nosec GOSEC-G304 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built

package rc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/nativelive"
	"github.com/vulnesis/belai/internal/session"
)

func TestPlanDeleteScansNowAndRefusesARunningSession(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	path := claudeStore(t, home, dir)
	d := nativeDaemon(t, nil, dir, home)
	key := nativelive.Key("claude-code", nsClaudeID, path)
	ctx := context.Background()
	// Nothing was listed yet: the plan's own scan finds it, just written.
	if _, why := d.planDelete(ctx, key, "", false); !strings.Contains(why, "may still be running") {
		t.Fatalf("why = %q", why)
	}
	if ds, why := d.planDelete(ctx, key, "", true); why != "" || len(ds) != 1 {
		t.Fatalf("confirmed: %v %q", ds, why)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	ds, why := d.planDelete(ctx, key, "", false)
	if why != "" || len(ds) != 1 {
		t.Fatalf("idle: %v %q", ds, why)
	}
	if _, err := ds[0].Run(ctx); err != nil {
		t.Fatal(err)
	}
	if _, why := d.planDelete(ctx, key, "", false); !strings.Contains(why, "not on this host") {
		t.Fatalf("deleted: %q", why)
	}
}

func TestPlanDeleteBelaiRecord(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	d := nativeDaemon(t, nil, dir, home)
	ctx := context.Background()
	const sid = "cccc1111-2222-4333-8444-555566667777"
	if _, why := d.planDelete(ctx, "", sid, false); !strings.Contains(why, "not on this host") {
		t.Fatalf("missing: %q", why)
	}
	store, err := session.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	key, err := session.KeyFor(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Import(key, sid, []session.Entry{{ID: "1", Type: "user", Content: "hi"}}); err != nil {
		t.Fatal(err)
	}
	bh, err := config.GlobalDir()
	if err != nil {
		t.Fatal(err)
	}
	files := []string{store.SessionPath(key, sid), filepath.Join(bh, "harness", "ledgers", sid+".jsonl"), d.sessionLog(sid)}
	for _, p := range files[1:] {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d.mu.Lock()
	d.sessions[sid] = &child{}
	d.mu.Unlock()
	if _, why := d.planDelete(ctx, "", sid, true); !strings.Contains(why, "still running") {
		t.Fatalf("running: %q", why)
	}
	d.mu.Lock()
	delete(d.sessions, sid)
	d.mu.Unlock()
	ds, why := d.planDelete(ctx, "", sid, false)
	if why != "" || len(ds) != 3 {
		t.Fatalf("plan = %v %q", ds, why)
	}
	for _, x := range ds {
		if _, err := x.Run(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range files {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s was left", p)
		}
	}
}
