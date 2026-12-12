// nosec GOSEC-G304 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built

package hostmgmt

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/nativeport"
)

const delSID = "aaaa1111-2222-4333-8444-555566667777"

// deleteEnv holds one session file and the hooks over it.
func deleteEnv(t *testing.T, level Level) (*env, string, *int) {
	t.Helper()
	rescans := 0
	var e *env
	e = newEnv(t, level, func(o *Options) {
		o.Hooks.RescanNative = func(context.Context) (int, error) { rescans++; return 7, nil }
		o.Hooks.PlanSessionDelete = func(_ context.Context, r SessionRef) (SessionDeletion, string) {
			if r.SessionID != delSID {
				return SessionDeletion{}, "that session is not on this host"
			}
			own, err := nativeport.OwnedUnder(o.UserHome, "s.jsonl")
			if err != nil {
				return SessionDeletion{}, err.Error()
			}
			return SessionDeletion{Parts: []nativeport.Deletion{{Owned: own, Notes: []string{"history stays"}}}}, ""
		}
	})
	p := filepath.Join(e.user, "s.jsonl")
	if err := os.WriteFile(p, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	return e, p, &rescans
}

func TestSessionDeleteNeedsItsPreview(t *testing.T) {
	e, p, rescans := deleteEnv(t, LevelConfig)
	act := func(dry bool, sha string) []*nodev1.HostActionUpdate {
		return e.act(&nodev1.HostAction{Kind: "session_delete", Params: map[string]string{"session_id": delSID}, DryRun: dry, PreviewSha256: sha})
	}
	e.wantRefused(act(false, ""), "needs a preview")
	dry := last(act(true, ""))
	if dry.GetState() != stateDone || !strings.Contains(dry.GetPreviewJson(), `"path":"~/s.jsonl"`) ||
		!strings.Contains(dry.GetPreviewJson(), `"size":5`) || !strings.Contains(dry.GetPreviewJson(), "history stays") {
		t.Fatalf("preview = %+v", dry)
	}
	if err := os.WriteFile(p, []byte("hello again"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.wantRefused(act(false, dry.GetPreviewSha256()), "preview stale")
	if _, err := os.Stat(p); err != nil {
		t.Fatal("a stale preview deleted the session")
	}
	dry = last(act(true, ""))
	if u := last(act(false, dry.GetPreviewSha256())); u.GetState() != stateDone || !strings.Contains(u.GetResultJson(), `"bytes_freed":11`) {
		t.Fatalf("delete = %+v", u)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("the session was left")
	}
	if *rescans != 1 {
		t.Fatalf("rescans = %d", *rescans)
	}
}

func TestSessionDeleteRefusals(t *testing.T) {
	e, _, _ := deleteEnv(t, LevelConfig)
	for want, params := range map[string]map[string]string{
		"names a session":   {},
		"native_key":        {"native_key": "../x"},
		"session_id":        {"session_id": "../x"},
		"unknown parameter": {"session_id": delSID, "path": "/etc"},
		"not on this host":  {"session_id": "bbbb1111-2222-4333-8444-555566667777"},
	} {
		e.wantRefused(e.act(&nodev1.HostAction{Kind: "session_delete", Params: params, DryRun: true}), want)
	}
	e.stopped = true
	e.wantRefused(e.act(&nodev1.HostAction{Kind: "session_delete", Params: map[string]string{"session_id": delSID}, DryRun: true}), "stopped")
	r, _, _ := deleteEnv(t, LevelRead)
	r.wantRefused(r.act(&nodev1.HostAction{Kind: "session_delete", Params: map[string]string{"session_id": delSID}, DryRun: true}), "needs config")
	if u := last(r.act(&nodev1.HostAction{Kind: "native_rescan"})); u.GetState() != stateDone || u.GetResultJson() != `{"sessions":7}` {
		t.Fatalf("rescan at the default gate = %+v", u)
	}
}
