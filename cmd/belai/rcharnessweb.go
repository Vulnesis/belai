package main

import (
	"sync"
	"time"

	"github.com/vulnesis/belai/internal/credentials"
	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/harnessrun"
)

// A harness session started from the website (docs/remote-control.md,
// "Third-party agents from the web") mirrors to the website and has no
// vault grant. Its key mode "handoff" means the keys this host already
// holds: the ones a provider_keys_install stored, or the owner's own.

// hostGrant is the host's own provider keys in the shape of a vault grant,
// so harnessrun.HandOff applies the same rules: only the variables the
// profile lists, only into the harness child's environment.
type hostGrant struct {
	mu      sync.Mutex
	secrets []credentials.GrantedSecret
}

func (g *hostGrant) ID() string { return "host" }

func (g *hostGrant) Secrets(time.Time) []credentials.GrantedSecret {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]credentials.GrantedSecret(nil), g.secrets...)
}

// Expires is zero: the keys are the host's, not lent for a time.
func (g *hostGrant) Expires() time.Time { return time.Time{} }

func (g *hostGrant) Drop() {
	g.mu.Lock()
	g.secrets = nil
	g.mu.Unlock()
}

// webHarnessGrant resolves the host's keys for one harness under a key
// mode. Own login (or "") hands nothing; nil also when the host holds no
// key the profile reads, and the harness then says so itself.
func webHarnessGrant(mode string, l *harness.Launch, open func() (*credentials.Resolver, error)) harnessrun.Grant {
	if mode != harnessrun.KeysHandoff || l == nil || len(l.GrantEnv) == 0 {
		return nil
	}
	r, err := open()
	if err != nil {
		return nil
	}
	secrets := r.SecretsFor(l.GrantEnv)
	if len(secrets) == 0 {
		return nil
	}
	return &hostGrant{secrets: secrets}
}
