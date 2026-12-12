// Package updater replaces an installed belai or Vulnesis CLI with a newer
// release, through the channel that binary came from: Homebrew, Scoop or a
// GitHub release binary. Anything else is never replaced.
//
// Keleustes asks for it (internal/hostmgmt, component_update), and its own
// crate kls-update applies the same rules to the programs on its machine; the
// two must agree.
//
//   - The channel is read from the binary's real path and the package
//     manager's records, never from what is on PATH.
//   - A release binary is recognised by its hash in its own version's
//     checksums.txt. What replaces it must be listed in a checksums.txt the
//     pinned release key signed, match its hash, and report the version asked
//     for, so an old signed release cannot be passed off as a new one.
//   - Only newer stable versions are installed. Nothing runs sudo.
//   - One update runs at a time per user (lock.go).
package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/proc"
	"github.com/vulnesis/belai/internal/version"
	"github.com/vulnesis/belai/internal/vulnetixcli"
)

// Component is a program this package updates, by its name on the wire.
type Component string

// The components.
const (
	Belai Component = "belai"
	CLI   Component = "cli"
)

// Channel is how a binary was installed, by its name on the wire.
type Channel string

// The channels.
const (
	Brew    Channel = "brew"
	Scoop   Channel = "scoop"
	Release Channel = "release"
	Other   Channel = "other"
)

const (
	tap    = "vulnesis/tap"
	bucket = "vulnesis"

	quick   = time.Minute
	lookup  = 10 * time.Second
	refresh = 5 * time.Minute
	install = 30 * time.Minute
)

func (c Component) bin() string {
	if c == CLI {
		return vulnetixcli.Binary
	}
	return "belai"
}

// pkg is the Homebrew formula and Scoop manifest.
func (c Component) pkg() string {
	if c == CLI {
		return "vulnesis"
	}
	return "belai"
}

func (c Component) repo() string {
	if c == CLI {
		return "Vulnesis/cli"
	}
	return "Vulnesis/belai"
}

// Label is the component's name for a person.
func (c Component) Label() string {
	if c == CLI {
		return "the Vulnesis CLI"
	}
	return "Belai"
}

// variants are the builds belai is released as; an update keeps the variant.
var variants = []string{"", "-no-classifier", "-bert-guardrails", "-bert-guardrails-jailbreak", "-pix-sandbox"}

// Installed is a program on this machine.
type Installed struct {
	Component Component
	// Path keeps leading to the newest installed version.
	Path    string
	Version vulnetixcli.Version
	Channel Channel
	// Why this binary is left to a person, and what they run, for Other.
	Why, Command string

	root  string // the Homebrew prefix or Scoop root
	asset string // the release asset it is
}

// Updater is the machine it works on. Zero fields take the real one.
type Updater struct {
	GOOS, GOARCH string
	HTTP         *http.Client
	// Releases are the release download bases, per component.
	Releases map[Component]string
	// Key is the base64 Ed25519 release key (ReleaseKey).
	Key string
	// Run runs a program and returns its output (both streams).
	Run func(ctx context.Context, env []string, argv ...string) (string, error)
}

func (u *Updater) run(ctx context.Context, d time.Duration, env []string, argv ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	f := u.Run
	if f == nil {
		f = runProgram
	}
	return f(ctx, env, argv...)
}

// runProgram runs argv without a shell, with credentials stripped from its
// environment, in its own process group.
func runProgram(ctx context.Context, env []string, argv ...string) (string, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // nosec GOSEC-G204 -- runs the update command argv for the detected install method
	cmd.Env = append(proc.ScrubbedEnv(), env...)
	proc.SetProcessGroup(cmd)
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	name := filepath.Base(argv[0])
	switch {
	case ctx.Err() != nil:
		return string(out), errors.New(name + " timed out")
	case err != nil:
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
			return string(out), fmt.Errorf("%s failed: %s", name, last)
		}
		return string(out), fmt.Errorf("%s failed: %w", name, err)
	}
	return string(out), nil
}

// versionRE is a whole release version; a development build ("dev",
// "0.5.1-3-gabc-dirty") is not one.
var versionRE = regexp.MustCompile(`^[vV]?\d+\.\d+\.\d+(-(alpha|beta|rc)[.\d]*)?$`)

// ParseVersion reads a release version.
func ParseVersion(s string) (vulnetixcli.Version, bool) {
	if !versionRE.MatchString(s) {
		return vulnetixcli.Version{}, false
	}
	return vulnetixcli.ParseVersion(s)
}

// Plain is v without its "v", as the wire and the checks compare it.
func Plain(v vulnetixcli.Version) string { return strings.TrimPrefix(v.String(), "v") }

// Newer reports whether a is a later release than b. Versions of the retired
// line rank below every other.
func Newer(a, b vulnetixcli.Version) bool {
	if c := version.LineCompare(a.Major, a.Minor, b.Major, b.Minor); c != 0 {
		return c > 0
	}
	return a.Compare(b) > 0
}

// VersionOf is the release version the program at path reports.
func (u *Updater) VersionOf(ctx context.Context, path string) (vulnetixcli.Version, error) {
	out, err := u.run(ctx, quick, nil, path, "--version")
	// A child another goroutine is starting may briefly hold a file just written.
	for n := 0; n < 20 && err != nil && strings.Contains(err.Error(), "text file busy"); n++ {
		time.Sleep(50 * time.Millisecond)
		out, err = u.run(ctx, quick, nil, path, "--version")
	}
	if err != nil {
		return vulnetixcli.Version{}, err
	}
	for _, w := range strings.Fields(out) {
		if v, ok := ParseVersion(strings.Trim(w, "(),:;")); ok {
			return v, nil
		}
	}
	return vulnetixcli.Version{}, errors.New(filepath.Base(path) + " reports no release version")
}

// Inspect looks at the program at path. It fails for a build that reports no
// release version: a development build is left alone.
func (u *Updater) Inspect(ctx context.Context, c Component, path string) (Installed, error) {
	exe := resolve(path)
	v, err := u.VersionOf(ctx, exe)
	if err != nil {
		return Installed{}, err
	}
	i := Installed{Component: c, Path: exe, Version: v}
	u.detect(ctx, &i, exe)
	// Reached through an old versioned path: what counts is what is installed.
	if i.Path != exe && resolve(i.Path) != exe {
		if i.Version, err = u.VersionOf(ctx, i.Path); err != nil {
			return Installed{}, err
		}
	}
	return i, nil
}

// resolve is the real file behind path: links followed, and a Scoop shim
// followed to the program it starts.
func resolve(path string) string {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = path
	}
	if strings.EqualFold(filepath.Base(filepath.Dir(real)), "shims") {
		shim := strings.TrimSuffix(real, filepath.Ext(real)) + ".shim"
		if b, err := os.ReadFile(shim); err == nil { // nosec GOSEC-G304 -- the install shim or receipt of this belai executable
			for _, l := range strings.Split(string(b), "\n") {
				if k, v, ok := strings.Cut(l, "="); ok && strings.TrimSpace(k) == "path" {
					return strings.Trim(strings.TrimSpace(v), `"`)
				}
			}
		}
	}
	return real
}

// above splits exe at the directory named marker.
func above(exe, marker string) (root string, rest []string, ok bool) {
	parts := strings.Split(filepath.ToSlash(exe), "/")
	for i, p := range parts {
		if strings.EqualFold(p, marker) {
			return filepath.FromSlash(strings.Join(parts[:i], "/")), parts[i+1:], true
		}
	}
	return "", nil, false
}

func readJSON(path string, v any) bool {
	b, err := os.ReadFile(path) // nosec GOSEC-G304 -- the install shim or receipt of this belai executable
	return err == nil && json.Unmarshal(b, v) == nil
}

func isDir(p string) bool {
	st, err := os.Stat(p) // nosec GOSEC-G304 -- the install shim or receipt of this belai executable
	return err == nil && st.IsDir()
}

func (i *Installed) other(why, command string) { i.Channel, i.Why, i.Command = Other, why, command }

// detect fills i's channel from exe.
func (u *Updater) detect(ctx context.Context, i *Installed, exe string) {
	c := i.Component
	if prefix, rest, ok := above(exe, "Cellar"); ok {
		var receipt struct {
			Source struct {
				Tap string `json:"tap"`
			} `json:"source"`
		}
		if len(rest) < 2 {
			i.other("an unfamiliar Homebrew layout", "brew upgrade --formula "+tap+"/"+c.pkg())
			return
		}
		readJSON(filepath.Join(prefix, "Cellar", rest[0], rest[1], "INSTALL_RECEIPT.json"), &receipt)
		if rest[0] != c.pkg() || receipt.Source.Tap != tap {
			i.other("installed from another Homebrew formula ("+receipt.Source.Tap+"/"+rest[0]+")",
				"brew uninstall "+rest[0]+" && brew install "+tap+"/"+c.pkg())
			return
		}
		i.Channel, i.root = Brew, prefix
		i.Path = filepath.Join(prefix, "opt", c.pkg(), "bin", c.bin())
		return
	}
	if root, rest, ok := above(exe, "apps"); ok && len(rest) >= 2 && (isDir(filepath.Join(root, "shims")) || isDir(filepath.Join(root, "buckets"))) {
		app := rest[0]
		current := filepath.Join(root, "apps", app, "current")
		var info struct {
			Bucket string `json:"bucket"`
		}
		readJSON(filepath.Join(current, "install.json"), &info)
		switch {
		case app != c.pkg() || info.Bucket != bucket:
			i.other("installed from another Scoop manifest ("+info.Bucket+"/"+app+")",
				"scoop uninstall "+app+"; scoop install "+bucket+"/"+c.pkg())
		case !writable(filepath.Join(root, "apps", app)):
			i.other("a global Scoop install needs an administrator", "scoop update -g "+app)
		default:
			i.Channel, i.root = Scoop, root
			i.Path = filepath.Join(current, filepath.Base(exe))
		}
		return
	}
	if strings.HasPrefix(exe, "/nix/store/") {
		i.other("managed by Nix", "update it in your Nix configuration or profile")
		return
	}
	u.detectRelease(ctx, i, exe)
}

// detectRelease recognises an unchanged release asset by its hash.
func (u *Updater) detectRelease(ctx context.Context, i *Installed, exe string) {
	manual := u.manual(i.Component)
	sums, found, err := u.checksums(ctx, i.Component, i.Version)
	if err != nil {
		i.other("could not check where it came from: "+err.Error(), manual)
		return
	}
	sha, err := fileSHA256(exe)
	if err != nil {
		i.other("its file cannot be read", manual)
		return
	}
	if found {
		for _, a := range u.assets(i.Component) {
			if sums[a] == sha {
				i.asset = a
			}
		}
	}
	dir := filepath.Dir(exe)
	switch {
	case i.asset == "":
		i.other("not a published release binary", manual)
	case !writable(dir):
		i.other(dir+" needs an administrator to change", manual)
	default:
		i.Channel = Release
	}
}

func (u *Updater) manual(c Component) string {
	if u.GOOS == "windows" {
		return "https://github.com/" + c.repo() + "/releases/latest"
	}
	return "curl -fsSL https://github.com/" + c.repo() + "/releases/latest/download/install.sh | sh"
}

// assets are the release assets that are c on this platform.
func (u *Updater) assets(c Component) []string {
	vs := []string{""}
	if c == Belai {
		vs = variants
	}
	var out []string
	for _, v := range vs {
		n := fmt.Sprintf("%s%s-%s-%s", c.bin(), v, u.GOOS, u.GOARCH)
		if u.GOOS == "windows" {
			n += ".exe"
		}
		out = append(out, n)
	}
	return out
}

// Outcome is what an update did.
type Outcome struct {
	From, To vulnetixcli.Version
	// SHA256 is the verified asset (release binaries only).
	SHA256 string
	// Note says why nothing changed.
	Note string
	// Held and Command: the package manager was told to keep this version, and
	// how a person lets it go.
	Held, Command string
}

// brewEnv is for a brew nobody watches: it asks for confirmation by default,
// and its cleanup would delete the version that is still running.
var brewEnv = []string{"HOMEBREW_NO_ASK=1", "HOMEBREW_NO_AUTO_UPDATE=1", "HOMEBREW_NO_INSTALL_CLEANUP=1", "HOMEBREW_NO_ENV_HINTS=1"}

func (u *Updater) scoop(i Installed) string {
	n := "scoop"
	if u.GOOS == "windows" {
		n = "scoop.cmd"
	}
	return filepath.Join(i.root, "shims", n)
}

// Update moves i towards to. A package manager decides which version there is
// and may trail the release for a while, which is no failure; a release binary
// goes to exactly to. Call it holding Lock.
func (u *Updater) Update(ctx context.Context, i Installed, to vulnetixcli.Version) (Outcome, error) {
	o := Outcome{From: i.Version, To: i.Version}
	if i.Channel == Other {
		return o, errors.New("not updated automatically: " + i.Why)
	}
	if to.Pre != "" {
		return o, errors.New(Plain(to) + " is not a stable release")
	}
	// Another program may have updated it since it was inspected.
	from, err := u.VersionOf(ctx, i.Path)
	if err != nil {
		return o, err
	}
	o.From, o.To = from, from
	if !Newer(to, from) {
		o.Note = "already installed"
		return o, nil
	}
	if i.Channel == Release {
		if o.SHA256, err = u.fromRelease(ctx, i, to); err != nil {
			return o, err
		}
	} else {
		var next vulnetixcli.Version
		if next, o.Held, o.Command, err = u.offered(ctx, i); err != nil {
			return o, err
		}
		if !Newer(next, from) || next.Pre != "" {
			o.Held, o.Command = "", ""
			o.Note = string(i.Channel) + " does not have " + Plain(to) + " yet"
			return o, nil
		}
		if o.Held != "" {
			o.Note = o.Held
			return o, nil
		}
		to = next
		if i.Channel == Brew {
			_, err = u.run(ctx, install, brewEnv, filepath.Join(i.root, "bin", "brew"), "upgrade", "--formula", tap+"/"+i.Component.pkg())
		} else {
			_, err = u.run(ctx, install, nil, u.scoop(i), "update", i.Component.pkg())
		}
		if err != nil {
			return o, err
		}
	}
	if o.To, err = u.VersionOf(ctx, i.Path); err != nil {
		return o, err
	}
	if Newer(to, o.To) {
		return o, fmt.Errorf("the update ran, but %s is still %s", i.Component.Label(), Plain(o.To))
	}
	return o, nil
}

// offered refreshes the package manager's catalogue and reads the version it
// has, and whether the person pinned or held the installed one.
func (u *Updater) offered(ctx context.Context, i Installed) (v vulnetixcli.Version, held, command string, err error) {
	none := fmt.Errorf("%s reports no version for %s", i.Channel, i.Component.pkg())
	if i.Channel == Scoop {
		if _, err = u.run(ctx, refresh, nil, u.scoop(i), "update"); err != nil {
			return v, "", "", err
		}
		var manifest struct {
			Version string `json:"version"`
		}
		var info struct {
			Hold bool `json:"hold"`
		}
		readJSON(filepath.Join(i.root, "buckets", bucket, "bucket", i.Component.pkg()+".json"), &manifest)
		v, ok := ParseVersion(manifest.Version)
		if !ok {
			return v, "", "", none
		}
		if readJSON(filepath.Join(i.root, "apps", i.Component.pkg(), "current", "install.json"), &info) && info.Hold {
			held, command = "held in Scoop", "scoop unhold "+i.Component.pkg()
		}
		return v, held, command, nil
	}
	brew := filepath.Join(i.root, "bin", "brew")
	if _, err = u.run(ctx, refresh, brewEnv, brew, "update", "--quiet"); err != nil {
		return v, "", "", err
	}
	out, err := u.run(ctx, quick, brewEnv, brew, "info", "--json=v2", "--formula", tap+"/"+i.Component.pkg())
	if err != nil {
		return v, "", "", err
	}
	var info struct {
		Formulae []struct {
			Versions struct {
				Stable string `json:"stable"`
			} `json:"versions"`
			Pinned bool `json:"pinned"`
		} `json:"formulae"`
	}
	// Warnings may come before and after the JSON.
	if at := strings.IndexByte(out, '{'); at >= 0 {
		_ = json.NewDecoder(strings.NewReader(out[at:])).Decode(&info)
	}
	if len(info.Formulae) == 0 {
		return v, "", "", none
	}
	v, ok := ParseVersion(info.Formulae[0].Versions.Stable)
	if !ok {
		return v, "", "", none
	}
	if info.Formulae[0].Pinned {
		held, command = "pinned in Homebrew", "brew unpin "+i.Component.pkg()
	}
	return v, held, command, nil
}
