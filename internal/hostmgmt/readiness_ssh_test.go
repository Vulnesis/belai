package hostmgmt

import (
	"context"
	"testing"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
)

// A fake `ssh -G`: github-work is an alias for github.com; every other host
// resolves to itself, as ssh does for a host with no Host block.
func fakeSSH(t *testing.T) *int {
	t.Helper()
	calls := 0
	old := sshHostResolver
	sshHostResolver = func(_ context.Context, alias string) string {
		calls++
		out := "user git\nhostname " + alias + "\nport 22\n"
		if alias == "github-work" {
			out = "user git\nhostname GitHub.com\nport 22\n"
		}
		return sshHostname(out)
	}
	sshCache.Lock()
	sshCache.m = map[string]sshCacheEntry{}
	sshCache.Unlock()
	t.Cleanup(func() { sshHostResolver = old })
	return &calls
}

func TestSSHAliasesReportTheRealHost(t *testing.T) {
	calls := fakeSSH(t)
	remotes := func(urls ...string) *nodev1.ReadinessRepo {
		r := &nodev1.ReadinessRepo{}
		for _, u := range urls {
			r.Remotes = append(r.Remotes, &nodev1.ReadinessRemote{Name: "origin", Url: u})
		}
		return r
	}
	repos := []*nodev1.ReadinessRepo{
		remotes("git@github-work:acme/api.git"),
		remotes("ssh://git@github-work/acme/web.git", "https://gitlab.com/acme/ops.git"),
		remotes("git@gitlab.com:acme/infra.git", "git@-oProxyCommand=x:acme/bad.git"),
	}
	resolveSSHAliases(context.Background(), repos)
	for i, want := range []struct{ host, forge string }{{"github.com", "github"}, {"github.com", "github"}} {
		rm := repos[i].Remotes[0]
		if rm.Host != want.host || rm.Forge != want.forge {
			t.Errorf("repo %d: host %q forge %q", i, rm.Host, rm.Forge)
		}
	}
	// https remotes, hosts that are no alias, and flag-like hosts are left
	// for Keleustes to work out.
	for _, rm := range []*nodev1.ReadinessRemote{repos[1].Remotes[1], repos[2].Remotes[0], repos[2].Remotes[1]} {
		if rm.Host != "" || rm.Forge != "" {
			t.Errorf("%s: host %q forge %q", rm.Url, rm.Host, rm.Forge)
		}
	}
	// github-work once (cached), gitlab.com once; never the flag.
	if *calls != 2 {
		t.Errorf("ssh ran %d times", *calls)
	}
	if got := remoteHostOf(repos[0].Remotes[0]); got != "github.com" {
		t.Errorf("remoteHostOf %q", got)
	}
	if got := remoteHostOf(repos[2].Remotes[0]); got != "gitlab.com" {
		t.Errorf("remoteHostOf %q", got)
	}
}

func TestSSHHostnameAndURLs(t *testing.T) {
	if got := sshHostname("user git\n  hostname Example.ORG \n"); got != "example.org" {
		t.Errorf("hostname %q", got)
	}
	if sshHostname("user git\n") != "" {
		t.Error("no hostname line")
	}
	for u, want := range map[string]bool{
		"git@host:a/b.git":         true,
		"ssh://git@host/a/b":       true,
		"git+ssh://host/a/b":       true,
		"https://host/a/b.git":     false,
		"/srv/git/a.git":           false,
		"file:///srv/git/a.git":    false,
		"http://host:8080/a/b.git": false,
	} {
		if isSSHURL(u) != want {
			t.Errorf("isSSHURL(%q) = %v", u, !want)
		}
	}
}
