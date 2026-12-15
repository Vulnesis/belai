package rc

import (
	"context"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/credentials"
	"github.com/vulnesis/belai/internal/factorylink"
	"github.com/vulnesis/belai/internal/modelfetch"
	"github.com/vulnesis/belai/internal/provider"
	"github.com/vulnesis/belai/internal/run"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// LocalModels says what a web-started session can run on here: the model a
// request that names none gets (the same order `belai rc-session` resolves
// it in), and the providers this host holds credentials for with the models
// each offers. The catalogue is static, plus a custom provider's own models
// list, plus what a local model server (ollama, llama-server) reports it
// serves, read at most every few minutes (liveCatalogue). Names only, never
// a key.
func LocalModels() *sessionsync.RCModels {
	wd, err := os.Getwd()
	if err != nil {
		return nil
	}
	settings, err := config.LoadMerged(wd)
	if err != nil {
		return nil
	}
	r, err := credentials.NewResolver(wd)
	if err != nil {
		return nil
	}
	live := func(name string) []string {
		if !isLocalServer(settings, name) {
			return nil
		}
		return liveCatalogue(name, func(ctx context.Context) ([]string, error) {
			return fetchModelIDs(ctx, name, r)
		})
	}
	return buildModelsLive(settings, config.LoadState, os.Getenv, r.ConfiguredProviders(), live)
}

// isLocalServer: the provider is a model server on this machine or the
// network, whose models are whatever it was started with.
func isLocalServer(s config.Settings, name string) bool {
	if p, ok := s.Providers[name]; ok {
		return p.Kind == "ollama" || p.Kind == "llama-server"
	}
	d, ok := provider.Lookup(name)
	return ok && d.Local
}

// fetchModelIDs reads a provider's live model list.
func fetchModelIDs(ctx context.Context, name string, src run.CredentialSource) ([]string, error) {
	cfg, _ := run.Prepare("", name, src)
	t := modelfetch.Target{Name: name, BaseURL: cfg.BaseURL, APIKey: cfg.APIKey, Auth: cfg.Auth, API: cfg.API, Kind: cfg.Kind, Firewall: cfg.Firewall}
	list, err := modelfetch.List(ctx, t, nil)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(list))
	for _, m := range list {
		ids = append(ids, m.ID)
	}
	return ids, nil
}

const (
	// liveTTL is how long a local server's model list is kept.
	liveTTL = 5 * time.Minute
	// liveRetry is how long a failed read is kept (the server may be off).
	liveRetry = time.Minute
	// liveTimeout bounds one read: the advert must not wait on a dead server.
	liveTimeout = 1500 * time.Millisecond
)

type liveEntry struct {
	at  time.Time
	ttl time.Duration
	ids []string
}

var (
	liveMu    sync.Mutex
	liveCache = map[string]liveEntry{}
	liveNow   = time.Now
)

// liveCatalogue returns the provider's live model ids, read with fetch at
// most every liveTTL (liveRetry after a failure, which yields none).
func liveCatalogue(name string, fetch func(context.Context) ([]string, error)) []string {
	liveMu.Lock()
	e, ok := liveCache[name]
	liveMu.Unlock()
	if ok && liveNow().Sub(e.at) < e.ttl {
		return e.ids
	}
	ctx, cancel := context.WithTimeout(context.Background(), liveTimeout)
	defer cancel()
	ids, err := fetch(ctx)
	e = liveEntry{at: liveNow(), ttl: liveTTL, ids: ids}
	if err != nil {
		e = liveEntry{at: liveNow(), ttl: liveRetry}
	}
	liveMu.Lock()
	liveCache[name] = e
	liveMu.Unlock()
	return e.ids
}

// overrideOK is what a provider, model or effort named by a request may look
// like: an identifier, not a flag or a path. Model ids carry '/', '@', ':'
// and '.', for example "@cf/moonshotai/kimi-k2.6".
func overrideOK(s string) bool {
	if len(s) > 200 || strings.HasPrefix(s, "-") {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune("._:/@+-", c):
		default:
			return false
		}
	}
	return true
}

// checkOverride refuses a start request whose provider, model or effort this
// host cannot honour, and returns the reason; "" means go ahead. A model on
// its own (no provider) belongs to the host's default provider. The provider
// must be one this host holds credentials for: the website validated it
// against the advertisement, but the host decides.
func checkOverride(prov, model, effort string, models func() *sessionsync.RCModels) string {
	if prov == "" && model == "" && effort == "" {
		return ""
	}
	for _, v := range []string{prov, model, effort} {
		if !overrideOK(v) {
			return "the model choice in that request is not valid"
		}
	}
	if prov == "" {
		return ""
	}
	if models != nil {
		if m := models(); m != nil {
			for _, p := range m.Providers {
				if p.Name == strings.ToLower(prov) {
					return ""
				}
			}
		}
	}
	return "this host has no credentials for provider " + prov
}

// hideProvider is a hook a build variant sets in init() to keep a provider
// out of the advertised list. Nil in the default build, which advertises every
// configured provider.
var hideProvider func(name string) bool

// defaultProvider is the provider a web session runs on when neither the
// settings, the saved state nor the environment name one. A build variant sets
// it in init(): the Pix Sandbox build runs on its built-in models.
var defaultProvider = "openai"

// buildModels is LocalModels with its inputs passed in and no live reads.
func buildModels(s config.Settings, loadState func() (config.State, error), env func(string) string, configured []string) *sessionsync.RCModels {
	return buildModelsLive(s, loadState, env, configured, nil)
}

// buildModelsLive is buildModels where live, when set, gives a provider's
// live model ids (a local model server's).
func buildModelsLive(s config.Settings, loadState func() (config.State, error), env func(string) string, configured []string, live func(string) []string) *sessionsync.RCModels {
	prov, model := config.SelectedModel(s, loadState)
	prov = strings.ToLower(strings.TrimSpace(prov))
	if prov == "" {
		prov = strings.ToLower(strings.TrimSpace(env("BELAI_PROVIDER")))
	}
	if prov == "" {
		prov = strings.ToLower(strings.TrimSpace(env("PI_PROVIDER")))
	}
	if prov == "" {
		prov = defaultProvider
	}
	if model == "" {
		model = run.DefaultModel(prov)
	}
	out := &sessionsync.RCModels{
		Default: sessionsync.RCModelDefault{
			Provider: prov, Model: model,
			Routed: s.Routing != nil && s.Routing.Kind == config.RoutingRouted,
		},
		Providers: []sessionsync.RCProvider{},
	}
	saved, _ := loadState()
	names := append([]string{}, configured...)
	sort.Strings(names)
	for _, name := range names {
		if hideProvider != nil && hideProvider(name) {
			continue
		}
		if len(out.Providers) >= sessionsync.MaxRCProviders {
			break
		}
		p := sessionsync.RCProvider{Name: name, Models: []string{}}
		add := func(id string) {
			id = strings.TrimSpace(id)
			if id == "" || len(p.Models) >= sessionsync.MaxRCModelsPerProvider {
				return
			}
			for _, have := range p.Models {
				if have == id {
					return
				}
			}
			p.Models = append(p.Models, id)
		}
		if d, ok := provider.Lookup(name); ok {
			add(d.DefaultModel)
			for _, m := range d.Models {
				add(m.ID)
			}
		}
		// A custom provider's own catalogue (a Keleustes local model names
		// the model its server serves).
		if cp, ok := s.Providers[name]; ok {
			for _, m := range cp.Models {
				add(m.ID)
			}
		}
		if live != nil {
			for _, id := range live(name) {
				add(id)
			}
		}
		// What the user last picked on this host belongs in its list even
		// when the static catalogue has never heard of it.
		if name == prov {
			add(model)
		}
		if saved.Provider == name {
			add(saved.Model)
		}
		out.Providers = append(out.Providers, p)
	}
	return out
}

// CheckModel refuses a provider, model or effort a web session's /model
// control names that this host cannot honour, and returns the reason; ""
// means go ahead. It is checkOverride against this host's own models.
func CheckModel(prov, model, effort string) string {
	return checkOverride(prov, model, effort, LocalModels)
}

// checkGrantOverride is checkOverride for work that carries a Keleustes vault
// grant: a provider the grant holds a key for needs no credentials on this
// host, only values of the right shape.
func checkGrantOverride(prov, model, effort string, models func() *sessionsync.RCModels, grant *factorylink.Grant) string {
	if grant != nil && prov != "" && slices.Contains(grant.Providers(), strings.ToLower(prov)) {
		for _, v := range []string{prov, model, effort} {
			if !overrideOK(v) {
				return "the model choice in that request is not valid"
			}
		}
		return ""
	}
	return checkOverride(prov, model, effort, models)
}
