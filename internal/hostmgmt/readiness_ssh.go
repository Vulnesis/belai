package hostmgmt

// SSH host aliases in remotes. A remote like "git@github-work:org/repo.git"
// names a Host block in ~/.ssh/config, not a forge. Keleustes reads
// "github-work" as an unknown host, so the clone never links to its forge
// repository. belai asks ssh what the alias stands for (`ssh -G`, which reads
// the local config and touches no network), the way kls-scan git.rs does on
// Keleustes' own machine, and reports the real host on the remote.

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
)

const (
	// sshResolveTimeout bounds one `ssh -G`: it reads files only.
	sshResolveTimeout = 5 * time.Second
	// sshResolveTTL keeps an answer (or a failure) this long, so a scan of
	// many clones on the same alias runs ssh once.
	sshResolveTTL = 10 * time.Minute
)

// sshHostResolver returns the host ssh connects to for alias, or "" when it
// cannot tell. Tests replace it.
var sshHostResolver = sshDashG

type sshCacheEntry struct {
	host string
	at   time.Time
}

var sshCache = struct {
	sync.Mutex
	m map[string]sshCacheEntry
}{m: map[string]sshCacheEntry{}}

// sshDashG runs `ssh -G <alias>` and reads its "hostname" line.
func sshDashG(ctx context.Context, alias string) string {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, sshResolveTimeout)
	defer cancel()
	out, err := exec.CommandContext(cctx, ssh, "-G", alias).Output() // nosec GOSEC-G204 -- fixed ssh argv, alias checked not to be a flag
	if err != nil {
		return ""
	}
	return sshHostname(string(out))
}

// sshHostname is the "hostname" value in `ssh -G` output, lower case.
func sshHostname(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "hostname "); ok {
			return strings.ToLower(strings.TrimSpace(v))
		}
	}
	return ""
}

// isSSHURL reports whether a remote URL goes over SSH (scp-style or ssh://).
func isSSHURL(u string) bool {
	return strings.HasPrefix(u, "ssh://") || strings.HasPrefix(u, "git+ssh://") ||
		(!strings.Contains(u, "://") && strings.Contains(u, ":"))
}

// realSSHHost is what alias resolves to, cached; "" when it is no alias.
func realSSHHost(ctx context.Context, alias string) string {
	// An option-looking host must never reach ssh as a flag.
	if alias == "" || strings.HasPrefix(alias, "-") {
		return ""
	}
	sshCache.Lock()
	e, ok := sshCache.m[alias]
	sshCache.Unlock()
	if ok && time.Since(e.at) < sshResolveTTL {
		return e.host
	}
	h := sshHostResolver(ctx, alias)
	if h == alias {
		h = ""
	}
	sshCache.Lock()
	sshCache.m[alias] = sshCacheEntry{host: h, at: time.Now()}
	sshCache.Unlock()
	return h
}

// resolveSSHAliases sets Host (and Forge) on SSH remotes whose host is an
// alias for another. Other remotes are left for Keleustes to work out.
func resolveSSHAliases(ctx context.Context, repos []*nodev1.ReadinessRepo) {
	for _, r := range repos {
		for _, rm := range r.GetRemotes() {
			if !isSSHURL(rm.GetUrl()) {
				continue
			}
			if real := realSSHHost(ctx, remoteHost(rm.GetUrl())); real != "" {
				rm.Host = real
				rm.Forge = forgeOfHost(real)
			}
		}
	}
}

// remoteHostOf is the remote's resolved host, else its URL's.
func remoteHostOf(rm *nodev1.ReadinessRemote) string {
	if h := rm.GetHost(); h != "" {
		return h
	}
	return remoteHost(rm.GetUrl())
}
