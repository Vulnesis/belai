package hostmgmt

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/vulnesis/belai/internal/products"
)

// BrokerTokenEnv is the grant variable a broker install's join token rides
// in. Keleustes mints it at send time; it is written to `kls-broker join` on
// stdin and never reaches argv, a file or the queue.
const BrokerTokenEnv = "KLS_BROKER_TOKEN"

// brokerTarget is where belai installs the broker itself.
func (m *Manager) brokerTarget() string {
	return filepath.Join(m.o.UserHome, ".local", "bin", products.BrokerBinary)
}

func (m *Manager) brokerSupported() bool { return m.o.GOOS == "linux" || m.o.GOOS == "darwin" }

// brokerDownload is the pinned Keleustes release asset, checked against that
// release's checksums.txt.
func (m *Manager) brokerDownload(version string) *Download {
	asset := m.assetName(products.BrokerBinary)
	base := strings.TrimRight(m.o.KeleustesReleases, "/") + "/" + version + "/"
	return &Download{URL: base + asset, Checksums: base + "checksums.txt", Asset: asset, To: m.brokerTarget()}
}

// inCellar reports a Homebrew install (the keleustes formula ships the
// broker beside keleustes).
func inCellar(path string) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = path
	}
	return strings.Contains(real, "/Cellar/")
}

func planBrokerInstall(ctx context.Context, c *call, pl *Plan) (*Plan, string) {
	m := c.m
	if !m.brokerSupported() {
		return nil, "the model broker runs on Linux and macOS"
	}
	if st := m.o.Prober.Probe(ctx, products.Broker, true); st != nil && (st.GetState() == "configured" || st.GetState() == "active") {
		return nil, "the model broker is already joined to Keleustes; use product_upgrade"
	}
	exe, ok := m.look(products.BrokerBinary)
	if !ok {
		if c.p["version"] == "" {
			return nil, "a broker install names the Keleustes release version to pin"
		}
		pl.Steps = append(pl.Steps, Step{Download: m.brokerDownload(c.p["version"])})
		exe = m.brokerTarget()
	}
	pl.Params["method"] = "direct"
	pl.Steps = append(pl.Steps,
		Step{Argv: []string{exe, "join"}, Stdin: BrokerTokenEnv, Timeout: 120},
		Step{Argv: []string{exe, "service", "install"}, Timeout: 120},
	)
	pl.Notes = []string{
		"the asset is checked against the release's checksums.txt",
		"the join token comes from Keleustes with this action and goes to kls-broker on stdin only",
		"the broker runs as this user's service (systemd user unit or launchd agent)",
	}
	return pl, ""
}

func planBrokerUpgrade(c *call, pl *Plan) (*Plan, string) {
	m := c.m
	exe, ok := m.look(products.BrokerBinary)
	if !ok {
		return nil, "the model broker is not installed"
	}
	if inCellar(exe) {
		pl.Params["method"] = "brew"
		pl.Steps = []Step{{Argv: []string{"brew", "upgrade", "vulnesis/tap/keleustes"}}}
	} else {
		if exe != m.brokerTarget() {
			return nil, "the broker was not installed by belai or Homebrew; upgrade it on the host"
		}
		if c.p["version"] == "" {
			return nil, "a broker upgrade names the Keleustes release version to pin"
		}
		pl.Params["method"], pl.Params["version"] = "direct", c.p["version"]
		pl.Steps = []Step{{Download: m.brokerDownload(c.p["version"]), Backup: exe + ".prev"}}
	}
	// Reinstalling the service restarts it on the new binary.
	pl.Steps = append(pl.Steps, Step{Argv: []string{exe, "service", "install"}, Timeout: 120})
	return pl, ""
}

func planBrokerUninstall(c *call, pl *Plan) (*Plan, string) {
	m := c.m
	exe, ok := m.look(products.BrokerBinary)
	if !ok {
		return nil, "the model broker is not installed"
	}
	pl.Steps = []Step{{Argv: []string{exe, "service", "uninstall"}, Timeout: 120}}
	switch {
	case inCellar(exe):
		pl.Notes = []string{"the binary stays: it belongs to the keleustes Homebrew formula"}
	case exe == m.brokerTarget():
		pl.Steps = append(pl.Steps, Step{Remove: exe})
	default:
		pl.Notes = []string{"the binary stays: belai did not install it"}
	}
	pl.Notes = append(pl.Notes, "the broker's data directory and its Keleustes identity are kept; revoke the node in Keleustes")
	return pl, ""
}
