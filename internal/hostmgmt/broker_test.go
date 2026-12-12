// nosec GOSEC-G304,GOSEC-G101 GOSEC-G703 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built; fixture credentials are fake values; test paths are built under t.TempDir or the test fixture home

package hostmgmt

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
)

// A broker install downloads the pinned asset, joins with the token from the
// action's grant on stdin (never argv, never a progress line) and installs
// the service; a send without the token fails at the join.
func TestBrokerInstallJoinsWithTheGrantTokenOnStdin(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "broker.log")
	asset := []byte("#!/bin/sh\necho \"argv: $*\" >> " + logf + "\ncase \"$1\" in\n" +
		"status) echo '{\"version\":\"0.1.0\",\"joined\":false,\"service\":\"absent\"}';;\n" +
		"join) cat >> " + logf + "; echo >> " + logf + "; echo joined;;\n" +
		"service) echo installed;;\nesac\n")
	sum := sha256.Sum256(asset)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "checksums.txt":
			fmt.Fprintf(w, "%s  kls-broker-linux-amd64\n", hex.EncodeToString(sum[:]))
		case "kls-broker-linux-amd64":
			_, _ = w.Write(asset)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, LevelProvision, func(o *Options) { o.KeleustesReleases = srv.URL })
	p := map[string]string{"product": "broker", "version": "v0.1.0-rc.8"}
	dry := last(e.act(&nodev1.HostAction{Kind: "product_install", DryRun: true, Params: p}))
	if dry.GetState() != stateDone || !strings.Contains(dry.GetPreviewJson(), `"stdin":"KLS_BROKER_TOKEN"`) {
		t.Fatalf("preview = %s %s %s", dry.GetState(), dry.GetError(), dry.GetPreviewJson())
	}

	// No grant: the join has no token and the install fails there.
	u := last(e.act(&nodev1.HostAction{Id: "b1", Kind: "product_install", PreviewSha256: dry.GetPreviewSha256(), Params: p}))
	if u.GetState() != stateFailed || !strings.Contains(u.GetError(), "KLS_BROKER_TOKEN") {
		t.Fatalf("no grant = %s %s", u.GetState(), u.GetError())
	}

	const token = "kls1.eyJ0ZXN0IjoxfQ.secret-part"
	grant := &nodev1.VaultGrant{GrantId: "join:1", ExpiresAtMs: time.Now().Add(time.Minute).UnixMilli(),
		Secrets: []*nodev1.VaultSecret{{Provider: "keleustes", Env: BrokerTokenEnv, Value: token}}}
	us := e.act(&nodev1.HostAction{Id: "b2", Kind: "product_install", PreviewSha256: dry.GetPreviewSha256(), Params: p, Vault: grant})
	if u := last(us); u.GetState() != stateDone {
		t.Fatalf("install = %s %s", u.GetState(), u.GetError())
	}
	for _, u := range us {
		for _, l := range u.GetLines() {
			if strings.Contains(l, "secret-part") {
				t.Fatalf("the token reached a progress line: %q", l)
			}
		}
	}
	b, _ := os.ReadFile(logf)
	if !strings.Contains(string(b), "argv: join\n"+token+"\nargv: service install\n") || strings.Contains(string(b), "argv: join "+token) {
		t.Fatalf("broker saw %q", b)
	}
	if _, err := os.Stat(filepath.Join(e.user, ".local", "bin", "kls-broker")); err != nil {
		t.Fatal("the broker was not installed")
	}
}

// Another action's grant is never taken, and a non-broker install takes none.
func TestOnlyAuthAndBrokerInstallTakeAGrant(t *testing.T) {
	for _, c := range []struct {
		a    *nodev1.HostAction
		want bool
	}{
		{&nodev1.HostAction{Kind: "product_auth"}, true},
		{&nodev1.HostAction{Kind: "product_install", Params: map[string]string{"product": "broker"}}, true},
		{&nodev1.HostAction{Kind: "product_install", DryRun: true, Params: map[string]string{"product": "broker"}}, false},
		{&nodev1.HostAction{Kind: "product_install", Params: map[string]string{"product": "cli"}}, false},
		{&nodev1.HostAction{Kind: "shell_exec"}, false},
	} {
		if got := takesGrant(c.a); got != c.want {
			t.Errorf("%s %v: %v", c.a.GetKind(), c.a.GetParams(), got)
		}
	}
}

// Uninstall stops the service and removes only a binary belai placed.
func TestBrokerUninstallRemovesOnlyItsOwnBinary(t *testing.T) {
	e := newEnv(t, LevelProvision)
	e.stub("kls-broker", `"service uninstall") echo removed;;`)
	dry := last(e.act(&nodev1.HostAction{Kind: "product_uninstall", DryRun: true, Params: map[string]string{"product": "broker"}}))
	if dry.GetState() != stateDone || strings.Contains(dry.GetPreviewJson(), `"remove"`) || !strings.Contains(dry.GetPreviewJson(), "belai did not install it") {
		t.Fatalf("preview = %s %s", dry.GetError(), dry.GetPreviewJson())
	}
}
