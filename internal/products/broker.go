package products

import (
	"context"
	"encoding/json"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
)

// BrokerBinary is Keleustes's local model broker (docs/keleustes.md#local-models).
const BrokerBinary = "kls-broker"

// brokerDoc is `kls-broker status --json`.
type brokerDoc struct {
	Version string `json:"version"`
	Joined  bool   `json:"joined"`
	NodeID  string `json:"node_id"`
	Service string `json:"service"`
}

// probeBroker reports the broker (Linux and macOS): installed, joined to
// Keleustes, and whether its user service runs.
func (p *Prober) probeBroker(ctx context.Context) *nodev1.ProductStatus {
	if p.GOOS != "linux" && p.GOOS != "darwin" {
		return &nodev1.ProductStatus{State: "unsupported"}
	}
	st := &nodev1.ProductStatus{State: "absent"}
	path, ok := p.lookPath(BrokerBinary)
	if !ok {
		return st
	}
	st.State, st.Path, st.InstallMethod = "installed", HomeRel(p.Home, path), "direct"
	var doc brokerDoc
	out, err := p.run(ctx, path, "status", "--json")
	if err != nil || out.Exit != 0 || !looksJSONObject(out.Stdout) || json.Unmarshal(out.Stdout, &doc) != nil {
		st.Degraded = append(st.Degraded, "status_json")
		return st
	}
	st.Version = version(doc.Version)
	if !doc.Joined {
		st.Checks = append(st.Checks, check("joined", "warn", "not joined to Keleustes"))
		return st
	}
	st.State = "configured"
	st.Checks = append(st.Checks, check("joined", "ok", "joined to Keleustes"))
	switch doc.Service {
	case "active":
		st.State = "active"
		st.Units = []string{"kls-broker: active"}
	case "inactive":
		st.Units = []string{"kls-broker: inactive"}
		st.Checks = append(st.Checks, check("service", "warn", "the broker service is not running"))
	default:
		st.Checks = append(st.Checks, check("service", "warn", "no broker service is installed"))
	}
	return st
}
