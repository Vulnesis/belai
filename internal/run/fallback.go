package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/decisions"
	"github.com/vulnesis/belai/internal/modelhealth"
	"github.com/vulnesis/belai/internal/resilience"
)

// Model fallbacks (docs/settings.md "Model fallbacks"). A tier's config
// carries its fallbacks; every chat call goes through withFallbacks, which
// asks the models in order and lets internal/modelhealth decide what each
// failure means: try the next model, leave this one out until restart, or
// stop every call until restart when the account is out of credit.

// failoverPolicy is the retry budget of a model that has a fallback after it:
// one more try for a dropped connection, none for a rate limit or an outage,
// which go to the next model instead of waiting.
var failoverPolicy = resilience.Policy{MaxAttempts: 2, Base: 500 * time.Millisecond, Cap: 2 * time.Second, Ceiling: 5 * time.Second, Jitter: 0.25}

// failoverClassifier is resilience.DefaultClassifier for a model with a
// fallback after it: a rate limit (anything carrying a Retry-After or a
// 429) is not waited on here, because the next model can answer now.
type failoverClassifier struct{}

func (failoverClassifier) Classify(err error) resilience.Verdict {
	v := resilience.DefaultClassifier{}.Classify(err)
	if v.Class == resilience.ClassRetryable && (v.RetryAfter > 0 || statusOf(err) == 429) {
		return resilience.Verdict{Class: resilience.ClassFatal, Reason: "fail over: " + v.Reason}
	}
	return v
}

// retryFor returns the retry policy and classifier of one model in a list.
func retryFor(failover bool) (resilience.Policy, resilience.Classifier) {
	if failover {
		return failoverPolicy, failoverClassifier{}
	}
	return defaultRetryPolicy, resilience.DefaultClassifier{}
}

func statusOf(err error) int {
	var sc resilience.StatusCoder
	if errors.As(err, &sc) {
		return sc.StatusCode()
	}
	return decisions.StatusOf(err)
}

func retryAfterOf(err error) time.Duration {
	var ra resilience.RetryAfterer
	if errors.As(err, &ra) {
		return ra.RetryAfter()
	}
	return decisions.RetryAfterOf(err)
}

// chain is a config's models in order: itself, then its fallbacks, each
// once. Fallbacks of fallbacks are not followed.
func chain(cfg Config) []Config {
	first := cfg
	first.Fallbacks = nil
	out := []Config{first}
	seen := map[string]bool{modelhealth.Key(first.Provider, first.Model): true}
	for _, f := range cfg.Fallbacks {
		f.Fallbacks = nil
		if f.FallbackLatency == 0 {
			f.FallbackLatency = cfg.FallbackLatency
		}
		k := modelhealth.Key(f.Provider, f.Model)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, f)
	}
	return out
}

var notifyOnce sync.Once

// healthNotices sends modelhealth's state changes to stderr, once wired. A
// session that shows them itself sets modelhealth.Default.Notify first.
func healthNotices() {
	notifyOnce.Do(func() {
		if modelhealth.Default.Notify == nil {
			modelhealth.Default.Notify = func(line string) { fmt.Fprintln(os.Stderr, "belai: "+line) }
		}
	})
}

// withFallbacks runs call on each model of cfg's chain until one answers.
// failover is true for every model but the last asked, which keeps the full
// retry budget because nothing comes after it.
func withFallbacks[T any](ctx context.Context, cfg Config, call func(ctx context.Context, c Config, failover bool) (T, error)) (T, error) {
	var zero T
	models := chain(cfg)
	if len(models) == 1 {
		// A model with no fallbacks behaves as before fallbacks existed: its
		// full retry budget, its own error, and no health bookkeeping.
		return call(ctx, models[0], false)
	}
	if err := modelhealth.Default.Halted(); err != nil {
		return zero, err
	}
	healthNotices()
	byKey := make(map[string]Config, len(models))
	keys := make([]string, 0, len(models))
	for _, m := range models {
		k := modelhealth.Key(m.Provider, m.Model)
		byKey[k] = m
		keys = append(keys, k)
	}
	order := modelhealth.Default.Order(keys)
	if len(order) == 0 {
		return zero, modelhealth.ErrAllDisabled
	}
	var lastErr error
	for i, k := range order {
		m := byKey[k]
		failover := i < len(order)-1
		v, err := call(ctx, m, failover)
		if err == nil {
			modelhealth.Default.Clear(k)
			return v, nil
		}
		lastErr = err
		act := modelhealth.Classify(statusOf(err), err.Error(), ctx.Err() != nil)
		if errors.Is(err, modelhealth.ErrLatency) && ctx.Err() == nil {
			act = modelhealth.Next
		}
		switch act {
		case modelhealth.Return:
			return zero, err
		case modelhealth.Halt:
			modelhealth.Default.Record(k, act, 0, err.Error())
			return zero, modelhealth.Default.Halted()
		case modelhealth.Disable:
			modelhealth.Default.Record(k, act, 0, err.Error())
		case modelhealth.Next:
			// A lone model is not cooled: there is nothing to fall back to,
			// and the next call should ask it again at once.
			if len(order) > 1 {
				modelhealth.Default.Record(k, act, retryAfterOf(err), err.Error())
			}
		}
	}
	return zero, lastErr
}

// latencyGuard runs do with a deadline of d on the part do covers (the
// response headers of a stream, the whole reply of a blocking call). keep
// leaves the derived context alive on success, for a stream whose body is
// still to be read. A guard that fires reports modelhealth.ErrLatency.
func latencyGuard[T any](ctx context.Context, d time.Duration, keep bool, do func(context.Context) (T, error)) (T, error) {
	if d <= 0 {
		d = modelhealth.DefaultLatency
	}
	cctx, cancel := context.WithCancel(ctx)
	var fired atomic.Bool
	t := time.AfterFunc(d, func() { fired.Store(true); cancel() })
	v, err := do(cctx)
	t.Stop()
	if err != nil || !keep {
		cancel()
	}
	if err != nil && fired.Load() && ctx.Err() == nil {
		return v, fmt.Errorf("%w (%s)", modelhealth.ErrLatency, d)
	}
	return v, err
}

// chatFallbacks drops the decision models from a classifier's fallbacks: a
// decision model never answers a chat request.
func chatFallbacks(in []Config) []Config {
	var out []Config
	for _, c := range in {
		if !isDecisionsTarget(c.Provider, c.Kind, c.Model) {
			out = append(out, c)
		}
	}
	return out
}

// decisionFallbacks keeps the OpenRouter decision models of a classifier's
// fallbacks, in order.
func decisionFallbacks(in []Config) []string {
	var out []string
	for _, c := range in {
		if c.Provider == "openrouter" && decisions.IsOpenRouterDecisionModel(c.Model) {
			out = append(out, c.Model)
		}
	}
	return out
}

// ResolveFallbacks resolves fallback targets against the config they back.
// A target with no provider, or the same provider, reuses that config's
// credentials and route with its own model; another provider is resolved
// through src. A target that cannot be configured is skipped and named in
// the returned notes, so one missing key never stops the models before it.
func ResolveFallbacks(primary Config, targets []config.RoutingTarget, src CredentialSource) ([]Config, []string) {
	var out []Config
	var notes []string
	for _, t := range targets {
		if t.Model == "" && t.Provider == "" {
			continue
		}
		p := t.Provider
		if p == "" {
			p = primary.Provider
		}
		if p == primary.Provider {
			c := primary
			c.Fallbacks, c.Classifier, c.Routing = nil, ClassifierConfig{}, RoutingConfig{}
			if t.Model != "" {
				c.Model = t.Model
			}
			out = append(out, c)
			continue
		}
		c, err := ResolveWithSource(t.Model, p, os.Getenv, src)
		if err != nil {
			notes = append(notes, fmt.Sprintf("fallback %s/%s skipped: %v", p, t.Model, err))
			continue
		}
		out = append(out, c)
	}
	return out, notes
}

// WithFallbacks resolves fallback_models, routing.fast_model.fallbacks and
// classifier.fallbacks onto a resolved config (after the classifier and
// routing are resolved), with fallback.latency_seconds on each tier.
func WithFallbacks(cfg Config, s config.Settings, src CredentialSource) (Config, []string) {
	if src == nil {
		src = EnvSource(os.Getenv)
	}
	lat := s.Fallback.Latency()
	var notes []string
	var n []string
	cfg.Fallbacks, n = ResolveFallbacks(cfg, s.FallbackModels, src)
	notes = append(notes, n...)
	cfg.FallbackLatency = lat
	if f := cfg.Routing.Fast; f != nil {
		fc := *f
		if s.Routing != nil && s.Routing.Fast != nil {
			fc.Fallbacks, n = ResolveFallbacks(fc, s.Routing.Fast.Fallbacks, src)
			notes = append(notes, n...)
		}
		fc.FallbackLatency = lat
		cfg.Routing.Fast = &fc
	}
	if s.Classifier != nil && len(s.Classifier.Fallbacks) > 0 {
		base := cfg.Classifier.config()
		if base.Provider == "" {
			base = cfg
		}
		cfg.Classifier.Fallbacks, n = ResolveFallbacks(base, s.Classifier.Fallbacks, src)
		notes = append(notes, n...)
	}
	cfg.Classifier.FallbackLatency = lat
	return cfg, notes
}
