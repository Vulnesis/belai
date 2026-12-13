// nosec GOSEC-G304,GOSEC-G703 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built; test paths are built under t.TempDir or the test fixture home

package updater

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func script(v string) string { return "#!/bin/sh\necho belai " + v + "\n" }

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

const asset = "belai-bert-guardrails-linux-amd64"

// releases serves files by path and returns an Updater that trusts key.
func releases(t *testing.T, files map[string]string) (*Updater, ed25519.PrivateKey) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell stubs")
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(b))
	}))
	t.Cleanup(srv.Close)
	return &Updater{GOOS: "linux", GOARCH: "amd64", Key: base64.StdEncoding.EncodeToString(pub),
		Releases: map[Component]string{Belai: srv.URL, CLI: srv.URL}}, priv
}

func publish(files map[string]string, key ed25519.PrivateKey, tag, body string) {
	sums := sum(body) + "  " + asset + "\n"
	files[tag+"/"+asset], files[tag+"/checksums.txt"] = body, sums
	if key != nil {
		files[tag+"/checksums.txt.sig"] = base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(sums))) + "\n"
	}
}

func TestReleaseBinary(t *testing.T) {
	_, otherKey, _ := ed25519.GenerateKey(nil)
	for _, tc := range []struct {
		name string
		edit func(files map[string]string, key ed25519.PrivateKey)
		want string // the error; "" installs
	}{
		{"signed", func(f map[string]string, k ed25519.PrivateKey) { publish(f, k, "v0.6.0", script("0.6.0")) }, ""},
		{"unsigned", func(f map[string]string, _ ed25519.PrivateKey) { publish(f, nil, "v0.6.0", script("0.6.0")) }, "is not signed"},
		{"another key", func(f map[string]string, _ ed25519.PrivateKey) { publish(f, otherKey, "v0.6.0", script("0.6.0")) }, "does not match its signature"},
		{"changed sums", func(f map[string]string, k ed25519.PrivateKey) {
			publish(f, k, "v0.6.0", script("0.6.0"))
			f["v0.6.0/checksums.txt"] += sum("x") + "  y\n"
		}, "does not match its signature"},
		{"changed asset", func(f map[string]string, k ed25519.PrivateKey) {
			publish(f, k, "v0.6.0", script("0.6.0"))
			f["v0.6.0/"+asset] = script("0.6.0") + "# more\n"
		}, "checksum mismatch"},
		{"an old release replayed", func(f map[string]string, k ed25519.PrivateKey) { publish(f, k, "v0.6.0", script("0.4.0")) }, "is really 0.4.0"},
		{"no such release", func(map[string]string, ed25519.PrivateKey) {}, "has no checksums.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{}
			u, key := releases(t, files)
			dir := t.TempDir()
			exe := filepath.Join(dir, "belai")
			write(t, exe, script("0.5.1"))
			// The installed release was published before releases were signed.
			publish(files, nil, "v0.5.1", script("0.5.1"))
			tc.edit(files, key)
			ctx := context.Background()
			i, err := u.Inspect(ctx, Belai, exe)
			if err != nil || i.Channel != Release || i.asset != asset {
				t.Fatalf("inspect: %+v, %v", i, err)
			}
			to, _ := ParseVersion("v0.6.0")
			o, err := u.Update(ctx, i, to)
			now, _ := os.ReadFile(exe)
			left, _ := os.ReadDir(dir)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want %q", err, tc.want)
				}
				if string(now) != script("0.5.1") || len(left) != 1 {
					t.Fatalf("a refused update changed the directory: %v", left)
				}
				return
			}
			if err != nil || Plain(o.To) != "0.6.0" || o.SHA256 != sum(script("0.6.0")) {
				t.Fatalf("%+v, %v", o, err)
			}
			prev, _ := os.ReadFile(PrevPath(exe))
			if string(now) != script("0.6.0") || string(prev) != script("0.5.1") || len(left) != 2 {
				t.Fatalf("after the swap: %v", left)
			}
			// Older and equal versions change nothing.
			old, _ := ParseVersion("v0.5.1")
			if o, err := u.Update(ctx, i, old); err != nil || o.Note != "already installed" {
				t.Fatalf("downgrade: %+v, %v", o, err)
			}
		})
	}
}

func TestOthersAreLeftAlone(t *testing.T) {
	u, _ := releases(t, map[string]string{})
	ctx := context.Background()
	dir := t.TempDir()
	exe := filepath.Join(dir, "belai")
	write(t, exe, script("0.5.1"))
	i, err := u.Inspect(ctx, Belai, exe)
	if err != nil || i.Channel != Other || !strings.Contains(i.Why, "not a published release") || i.Command == "" {
		t.Fatalf("%+v, %v", i, err)
	}
	to, _ := ParseVersion("v0.6.0")
	if _, err := u.Update(ctx, i, to); err == nil {
		t.Fatal("an unrecognised binary was updated")
	}
	for _, v := range []string{"dev", "0.5.1-3-gabc123-dirty"} {
		write(t, exe, script(v))
		if _, err := u.Inspect(ctx, Belai, exe); err == nil {
			t.Fatalf("%s is not a release", v)
		}
	}
}

// brew is a Homebrew with belai 0.5.1 from tap, whose tap offers offer.
func brew(t *testing.T, from, offer, pinned string) (*Updater, string, string) {
	t.Helper()
	u, _ := releases(t, nil)
	prefix, _ := filepath.EvalSymlinks(t.TempDir())
	keg := filepath.Join(prefix, "Cellar", "belai")
	write(t, filepath.Join(keg, "0.5.1", "bin", "belai"), script("0.5.1"))
	write(t, filepath.Join(keg, "0.5.1", "INSTALL_RECEIPT.json"), `{"source":{"tap":"`+from+`"}}`)
	link := filepath.Join(prefix, "opt", "belai")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(keg, "0.5.1"), link); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(prefix, "log")
	write(t, filepath.Join(prefix, "bin", "brew"), `#!/bin/sh
echo "$* cleanup=$HOMEBREW_NO_INSTALL_CLEANUP" >> `+log+`
case "$1" in
info) echo "Warning: noise"; echo '{"formulae":[{"versions":{"stable":"`+offer+`"},"pinned":`+pinned+`}]}' ;;
upgrade) mkdir -p `+keg+`/`+offer+`/bin && sed 's/0.5.1/`+offer+`/' `+keg+`/0.5.1/bin/belai > `+keg+`/`+offer+`/bin/new &&
  cp -p `+keg+`/0.5.1/bin/belai `+keg+`/`+offer+`/bin/belai && cat `+keg+`/`+offer+`/bin/new > `+keg+`/`+offer+`/bin/belai &&
  ln -sfn `+keg+`/`+offer+` `+link+` ;;
esac
`)
	return u, filepath.Join(keg, "0.5.1", "bin", "belai"), log
}

func TestHomebrewDecidesTheVersion(t *testing.T) {
	ctx := context.Background()
	to, _ := ParseVersion("v0.6.0")
	for _, tc := range []struct{ name, offer, pinned, now, note, held string }{
		{"upgrades", "0.6.0", "false", "0.6.0", "", ""},
		{"the tap is behind", "0.5.1", "false", "0.5.1", "brew does not have 0.6.0 yet", ""},
		{"pinned", "0.6.0", "true", "0.5.1", "pinned in Homebrew", "brew unpin belai"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, exe, log := brew(t, tap, tc.offer, tc.pinned)
			i, err := u.Inspect(ctx, Belai, exe)
			if err != nil || i.Channel != Brew || !strings.HasSuffix(i.Path, "/opt/belai/bin/belai") {
				t.Fatalf("%+v, %v", i, err)
			}
			o, err := u.Update(ctx, i, to)
			if err != nil || Plain(o.To) != tc.now || o.Note != tc.note || o.Command != tc.held {
				t.Fatalf("%+v, %v", o, err)
			}
			ran, _ := os.ReadFile(log)
			if up := strings.Contains(string(ran), "upgrade --formula vulnesis/tap/belai cleanup=1"); up != (tc.now == "0.6.0") {
				t.Fatalf("brew ran:\n%s", ran)
			}
			// Seen through the old versioned path, the new version counts.
			if i, err = u.Inspect(ctx, Belai, exe); err != nil || Plain(i.Version) != tc.now {
				t.Fatalf("after: %+v, %v", i, err)
			}
		})
	}
	u, exe, _ := brew(t, "someone/else", "0.6.0", "false")
	if i, err := u.Inspect(ctx, Belai, exe); err != nil || i.Channel != Other || !strings.Contains(i.Why, "someone/else/belai") {
		t.Fatalf("another tap: %+v, %v", i, err)
	}
}

func TestScoop(t *testing.T) {
	u, _ := releases(t, nil)
	root, _ := filepath.EvalSymlinks(t.TempDir())
	app := filepath.Join(root, "apps", "vulnesis", "current")
	write(t, filepath.Join(app, "vulnesis"), script("0.1.0"))
	write(t, filepath.Join(app, "install.json"), `{"bucket":"vulnesis","hold":true}`)
	write(t, filepath.Join(root, "buckets", "vulnesis", "bucket", "vulnesis.json"), `{"version":"0.2.0"}`)
	write(t, filepath.Join(root, "shims", "vulnesis.shim"), `path = "`+filepath.Join(app, "vulnesis")+`"`)
	write(t, filepath.Join(root, "shims", "vulnesis"), "shim")
	write(t, filepath.Join(root, "shims", "scoop"), "#!/bin/sh\n[ $# = 1 ] || echo '#!/bin/sh\necho 0.2.0' > "+filepath.Join(app, "vulnesis")+"\n")
	ctx := context.Background()
	i, err := u.Inspect(ctx, CLI, filepath.Join(root, "shims", "vulnesis"))
	if err != nil || i.Channel != Scoop {
		t.Fatalf("%+v, %v", i, err)
	}
	to, _ := ParseVersion("v0.2.0")
	if o, err := u.Update(ctx, i, to); err != nil || o.Held != "held in Scoop" || Plain(o.To) != "0.1.0" {
		t.Fatalf("held: %+v, %v", o, err)
	}
	write(t, filepath.Join(app, "install.json"), `{"bucket":"vulnesis"}`)
	if o, err := u.Update(ctx, i, to); err != nil || Plain(o.To) != "0.2.0" {
		t.Fatalf("%+v, %v", o, err)
	}
}

func TestNewer(t *testing.T) {
	up := []string{"0.100.0", "0.176.3", "0.0.1", "0.1.0-rc.1", "0.1.0", "0.5.1", "1.0.0"}
	for i := range up {
		for j := range up {
			a, _ := ParseVersion(up[i])
			b, _ := ParseVersion(up[j])
			if Newer(a, b) != (i > j) {
				t.Errorf("Newer(%s, %s) = %v", up[i], up[j], i <= j)
			}
		}
	}
}

func TestLockIsSharedAndExclusive(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LOCALAPPDATA", home)
	ctx := context.Background()
	release, err := Lock(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(ctx, 0); !errors.Is(err, ErrBusy) {
		t.Fatalf("second holder: %v", err)
	}
	release()
	again, err := Lock(ctx, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	again()
	if runtime.GOOS != "windows" {
		// The path Keleustes and kls-broker lock (kls-update/src/lock.rs).
		if _, err := os.Stat(filepath.Join(home, ".cache", "vulnesis", "update.lock")); err != nil {
			t.Fatal(err)
		}
	}
}
