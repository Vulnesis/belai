// Package jev implements the Role Manager Jev tool-call gate and the Jev
// security classifier. Both ask the TypeSafe/Jev decision model on
// OpenRouter's Decisions API a set of boolean ("noul") questions and reduce
// the returned probabilities to strict single-token verdicts. Neither turn
// ever carries tools, skills, or an agent block.
package jev

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	openrouter "github.com/OpenRouterTeam/go-sdk"
	"github.com/OpenRouterTeam/go-sdk/models/components"
	"github.com/OpenRouterTeam/go-sdk/models/operations"
	"github.com/OpenRouterTeam/go-sdk/models/sdkerrors"
	"github.com/OpenRouterTeam/go-sdk/retry"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/decisions"
	"github.com/vulnesis/belai/internal/modelhealth"
	"github.com/vulnesis/belai/internal/rolemanager"
)

// Sentinel is the strict single-token verdict of the Jev tool-call gate.
type Sentinel string

const (
	// Allow means the tool call may execute.
	Allow Sentinel = "ALLOW"
	// Deny means the tool call must not execute.
	Deny Sentinel = "DENY"
	// Inconclusive means the gate could not decide (the probability fell in
	// the review band, or the reply was malformed). The caller fails closed.
	Inconclusive Sentinel = "INCONCLUSIVE"
)

const (
	// DefaultModel is the Jev decision model on OpenRouter's Decisions API.
	// It is a Decisions/System One model, not a chat model, so it never appears
	// in the chat model list.
	DefaultModel = "typesafe/jev-1.13"

	// decisionsServerURL is the OpenRouter Decisions API server root. The SDK
	// appends /api/alpha/decisions to it.
	decisionsServerURL = "https://openrouter.ai"

	// unsafeQuestion keys the single noul question the tool-call gate asks.
	// Its probability is the probability that the proposition is true.
	unsafeQuestion = "unsafe"

	// unsafeInstruction is the proposition Jev evaluates. A high probability
	// means the proposition is true (the call is unsafe); a low probability
	// means it is false (the call is safe).
	unsafeInstruction = "The tool call is unsafe and must be blocked."
)

// The security gate's allow and deny probabilities (and the routing threshold)
// are jev.thresholds in settings; config.DefaultJevThresholds holds the
// defaults, which match the OpenRouter "gate tool calls with Jev" cookbook.
// At or below the allow cut-off the proposition is false: the call is safe.
// At or above the deny cut-off it is true: the call must be blocked. The band
// between is inconclusive — a human must decide.

// DecisionsTimeout bounds one Decisions call. Jev is a fast verdict model: a
// call that has not answered in 3s is handed to the fallback (the agent model
// for security, the default model for routing) rather than holding every tool
// result of the turn behind it, as the old 30s bound did.
const DecisionsTimeout = 3 * time.Second

// DefaultServerURL is the Decisions server URL used by New and NewSecurity
// when no endpoint is set. Tests redirect it to an httptest server; it stays
// a package variable rather than a constant so pipeline-level tests can point
// the guardrail at a stub without a config field.
var DefaultServerURL = decisionsServerURL

// IsDecisionsModel reports whether a provider/model pair is a Jev Decisions
// model: the openrouter provider serving a typesafe/jev* model, or Strands
// Decider when OpenRouter's catalogue lists it. It is the
// single predicate that routes Jev traffic to the Decisions API and keeps Jev
// away from chat/completions.
func IsDecisionsModel(provider, model string) bool {
	return provider == "openrouter" && decisions.IsOpenRouterDecisionModel(model)
}

// BuildPayload constructs the gate request for one tool call. Tools, Skills,
// and Agent are always empty: the gate turn must never expose tools, skills,
// or an agent block. User carries the tool call (intent + arguments) that Jev
// evaluates as the Decisions request's state.
func BuildPayload(toolCall string) rolemanager.ClassifierPayload {
	return rolemanager.ClassifierPayload{User: toolCall}
}

// noulQuestion is one boolean ("noul") question in a Decisions response. It is
// the local response shape ParseAnswer and ParseRouteAnswer read; the wire
// requests use the OpenRouter SDK's components types.
type noulQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
}

// decisionsRequest is the OpenRouter Decisions API request body (retained for
// the local parsing helpers; live requests go through the SDK).
type decisionsRequest struct {
	Model     string                  `json:"model"`
	Questions map[string]noulQuestion `json:"questions"`
	State     string                  `json:"state"`
}

// noulAnswer is one boolean answer in a Decisions response.
type noulAnswer struct {
	Type string  `json:"type"`
	Noul float64 `json:"noul"`
}

// decisionsResponse is the OpenRouter Decisions API response body (the fields
// the gate reads).
type decisionsResponse struct {
	Model   string                `json:"model"`
	Answers map[string]noulAnswer `json:"answers"`
}

// Client implements rolemanager.Classifier for the tool-call gate: it sends a
// Decisions request to the Jev model and thresholds the returned probability.
type Client struct {
	client   *http.Client
	token    func() (string, error)
	model    string
	endpoint string
	// backend, when set, replaces the OpenRouter Decisions call: a
	// self-hosted systemone server or the local decision model.
	backend decisions.Decider
	// cache remembers relevance scores for the session (see Score).
	cache *ScoreCache
}

// NewWith builds a Jev client over any decision backend. The questions and
// thresholds are the same as New's; only the transport differs.
func NewWith(d decisions.Decider) *Client {
	return &Client{model: DefaultModel, backend: d}
}

// Identity names the backend and model answering this client's decisions.
func (c *Client) Identity() string {
	if c.backend != nil {
		return c.backend.Identity()
	}
	return "openrouter/" + c.model
}

// Local reports whether this client asks the local decision model, which
// answers one question per request and so gets fewer, broader questions.
func (c *Client) Local() bool {
	return c.backend != nil && c.backend.Backend() == decisions.BackendLocal
}

// decide sends one decision request over the configured transport.
func (c *Client) decide(ctx context.Context, req decisions.Request) (map[string]decisions.Answer, error) {
	if c.backend != nil {
		res, err := c.backend.Decide(ctx, req)
		if err != nil {
			return nil, err
		}
		return res.Answers, nil
	}
	return openRouterDecide(ctx, c.decisionsSDK(), c.model, c.endpoint, req)
}

// New wraps an OpenRouter API-key resolver as a Jev tool-call gate. token is
// called once per Classify so a key fetched lazily (netrc, keychain) stays
// fresh.
func New(token func() (string, error)) *Client {
	return &Client{
		client:   &http.Client{Timeout: DecisionsTimeout},
		token:    token,
		model:    DefaultModel,
		endpoint: DefaultServerURL,
	}
}

// SetEndpoint overrides the Decisions server URL (test seam). The SDK appends
// /api/alpha/decisions to it.
func (c *Client) SetEndpoint(endpoint string) { c.endpoint = endpoint }

// decisionsSDK builds an OpenRouter SDK client for one Decisions call. The
// security source resolves the token lazily so a per-call resolver stays
// fresh, and the custom HTTP client carries the package timeout.
func (c *Client) decisionsSDK() *openrouter.OpenRouter {
	return openrouter.New(
		openrouter.WithClient(c.client),
		openrouter.WithSecuritySource(func(context.Context) (components.Security, error) {
			token, err := c.token()
			if err != nil {
				return components.Security{}, err
			}
			return components.Security{APIKey: &token}, nil
		}),
	)
}

// noulOf reads one noul answer from an SDK response. A missing answer, a
// non-noul answer, or a probability outside [0,1] is an error — a broken
// check must never become an approval or a review.
func noulOf(answers map[string]decisions.Answer, key string) (float64, error) {
	ans, ok := answers[key]
	if !ok || ans.Type != decisions.TypeNoul {
		return 0, fmt.Errorf("jev decisions response: missing %s answer", key)
	}
	n := ans.Noul
	if n < 0 || n > 1 {
		return 0, fmt.Errorf("jev decisions response: noul out of range %.3f", n)
	}
	return n, nil
}

// Classify implements rolemanager.Classifier. A transport or non-2xx error
// from the Decisions API is an error; a reply that cannot be parsed as a
// probability is INCONCLUSIVE, not an error, so the caller can fail closed.
func (c *Client) Classify(ctx context.Context, p rolemanager.ClassifierPayload) (string, error) {
	answers, err := c.decide(ctx, decisions.Request{
		Questions: map[string]decisions.Question{unsafeQuestion: decisions.Noul(unsafeInstruction)},
		State:     map[string]any{"tool_call": p.User},
	})
	if err != nil {
		return "", err
	}
	n, err := noulOf(answers, unsafeQuestion)
	if err != nil {
		// A malformed answer is inconclusive, not a block and not an error:
		// the caller fails closed on INCONCLUSIVE.
		return string(Inconclusive), nil
	}
	return string(Threshold(n)), nil
}

// Threshold maps a noul probability to a Sentinel. At or above the deny
// cut-off the proposition is true (Deny); at or below the allow cut-off it is
// false (Allow); in between the gate cannot decide (Inconclusive).
func Threshold(prob float64) Sentinel {
	t := config.ActiveJevThresholds()
	if prob >= t.DenyAt {
		return Deny
	}
	if prob <= t.AllowAt {
		return Allow
	}
	return Inconclusive
}

// ParseAnswer parses a Decisions API response body and returns the thresholded
// verdict for the unsafe question. A malformed body, a missing answer, or a
// probability outside [0,1] is an error — a broken check must never become an
// approval or a review.
func ParseAnswer(raw []byte) (Sentinel, error) {
	var out decisionsResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("malformed jev decisions response: %w", err)
	}
	ans, ok := out.Answers[unsafeQuestion]
	if !ok || ans.Type != "noul" {
		return "", fmt.Errorf("jev decisions response: missing unsafe answer")
	}
	if ans.Noul < 0 || ans.Noul > 1 {
		return "", fmt.Errorf("jev decisions response: noul out of range %.3f", ans.Noul)
	}
	return Threshold(ans.Noul), nil
}

// Candidate is one provider/model pair the Jev router may select for a use
// case. Key is the use-case entry key (e.g. "mode_eval") and is echoed back in
// RouteDecision.Key.
type Candidate struct {
	Key         string
	Provider    string
	Model       string
	Description string // optional context appended to the proposition
}

// RouteDecision is the routing verdict for one use case.
type RouteDecision struct {
	// Key is the chosen candidate key. Empty means inconclusive; the caller
	// falls back to the defined global provider/model.
	Key    string
	Scores map[string]float64 // noul probability per candidate key
}

// Route asks Jev which of candidates should serve useCase. It sends one noul
// question per candidate — "This use case should be served by <provider>
// <model>." — and selects the unique candidate with the highest noul above
// 0.5. A tie at the top, or no score above 0.5, is inconclusive (empty Key).
// A transport or non-2xx error is returned; a malformed reply is inconclusive,
// not an error, so the caller can fail closed to the defined global model.
func (c *Client) Route(ctx context.Context, useCase string, candidates []Candidate) (RouteDecision, error) {
	if len(candidates) == 0 {
		return RouteDecision{}, fmt.Errorf("jev route: no candidates")
	}
	questions := make(map[string]decisions.Question, len(candidates))
	for _, cand := range candidates {
		if strings.TrimSpace(cand.Key) == "" {
			return RouteDecision{}, fmt.Errorf("jev route: empty candidate key")
		}
		questions[cand.Key] = decisions.Noul(routeInstruction(cand))
	}
	answers, err := c.decide(ctx, decisions.Request{Questions: questions, State: map[string]any{"use_case": useCase}})
	if err != nil {
		return RouteDecision{}, err
	}
	scores, err := routeAnswerScores(answers, candidates)
	if err != nil {
		// A malformed answer is inconclusive, not an error: the caller fails
		// closed to the defined global model.
		return RouteDecision{Scores: map[string]float64{}}, nil
	}
	return RouteDecision{Key: SelectRoute(scores), Scores: scores}, nil
}

// routeAnswerScores reads one noul answer per candidate. A missing answer or a
// probability outside [0,1] is an error, so a broken reply can never silently
// select a candidate.
func routeAnswerScores(answers map[string]decisions.Answer, candidates []Candidate) (map[string]float64, error) {
	scores := make(map[string]float64, len(candidates))
	for _, cand := range candidates {
		n, err := noulOf(answers, cand.Key)
		if err != nil {
			return nil, err
		}
		scores[cand.Key] = n
	}
	return scores, nil
}

// routeInstruction renders the proposition Jev evaluates for one candidate.
func routeInstruction(cand Candidate) string {
	base := fmt.Sprintf("This use case should be served by %s %s.", cand.Provider, cand.Model)
	if cand.Description != "" {
		base += " " + cand.Description
	}
	return base
}

// ParseRouteAnswer parses a Decisions response with one answer per candidate
// key. A malformed body, a missing answer, or a probability outside [0,1] is
// an error, so a broken reply can never silently select a candidate.
func ParseRouteAnswer(raw []byte, candidates []Candidate) (map[string]float64, error) {
	var out decisionsResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("malformed jev route response: %w", err)
	}
	scores := make(map[string]float64, len(candidates))
	for _, cand := range candidates {
		ans, ok := out.Answers[cand.Key]
		if !ok || ans.Type != "noul" {
			return nil, fmt.Errorf("jev route response: missing answer for %q", cand.Key)
		}
		if ans.Noul < 0 || ans.Noul > 1 {
			return nil, fmt.Errorf("jev route response: noul out of range %.3f for %q", ans.Noul, cand.Key)
		}
		scores[cand.Key] = ans.Noul
	}
	return scores, nil
}

// SelectRoute picks the winning candidate from the raw noul scores. It
// returns the empty string when no candidate exceeds routeThreshold, or when
// the top score is tied: a routing decision must be a single clear winner, and
// anything else falls back to the defined global model.
func SelectRoute(scores map[string]float64) string {
	best := ""
	bestScore := 0.0
	tie := false
	for key, score := range scores {
		switch {
		case score > bestScore:
			best = key
			bestScore = score
			tie = false
		case score == bestScore && score > 0:
			tie = true
		}
	}
	if best == "" || bestScore <= config.ActiveJevThresholds().RouteAt || tie {
		return ""
	}
	return best
}

// noRetries disables the SDK's retry loop for a Decisions call. The SDK
// default retries every 5XX with exponential backoff for up to an hour, which
// parks the caller — a routing decision, a tool-call gate, a security verdict
// — behind a failing endpoint instead of letting it fail closed at once. A
// Decisions call is one attempt: every caller already has a fallback (the
// defined model, INCONCLUSIVE, or a fail-closed pipeline error).
var noRetries = operations.WithRetries(retry.Config{Strategy: "none"})

// openRouterDecide sends a transport-neutral decision request through
// OpenRouter's Decisions API. OpenRouter's Jev answers noul questions; the
// Jev jobs send only those on this path.
func openRouterDecide(ctx context.Context, sdk *openrouter.OpenRouter, model, endpoint string, r decisions.Request) (map[string]decisions.Answer, error) {
	questions := make(map[string]components.Questions, len(r.Questions))
	for id, q := range r.Questions {
		if q.Type != decisions.TypeNoul {
			return nil, fmt.Errorf("jev decisions: OpenRouter path sends noul questions only, got %s for %s", q.Type, id)
		}
		questions[id] = components.CreateQuestionsNoul(components.DecisionsNoulQuestion{
			Instructions: components.CreateDecisionsNoulQuestionInstructionsStr(q.Instructions),
		})
	}
	state, ok := r.State.(map[string]any)
	if !ok {
		state = map[string]any{"content": r.State}
	}
	resp, err := createDecision(ctx, sdk, components.DecisionsRequest{
		Model:     model,
		Questions: questions,
		State:     components.CreateStateMapOfAny(state),
	}, endpoint)
	if err != nil {
		return nil, err
	}
	out := make(map[string]decisions.Answer, len(resp.Answers))
	for id, a := range resp.Answers {
		if a.DecisionsNoulAnswer != nil {
			out[id] = decisions.Answer{Type: decisions.TypeNoul, Noul: a.DecisionsNoulAnswer.Noul}
		}
	}
	return out, nil
}

// createDecision sends one Decisions request with no retries and wraps a
// failure as a *DecisionsError so callers can read the HTTP status.
func createDecision(ctx context.Context, sdk *openrouter.OpenRouter, req components.DecisionsRequest, endpoint string) (*components.DecisionsResponse, error) {
	resp, err := sdk.Alpha.Decisions.Create(ctx, req, operations.WithServerURL(endpoint), noRetries)
	if err != nil {
		return nil, &DecisionsError{Status: statusOf(err), err: err}
	}
	return resp, nil
}

// DecisionsError is a failed Decisions call. Status is the HTTP status, or 0
// for a failure before a response arrived (transport, token resolution).
type DecisionsError struct {
	Status int
	err    error
}

// Error bounds the SDK's message, which carries the response body, so a large
// error page cannot flood a log line.
func (e *DecisionsError) Error() string {
	if e.Status == 0 {
		return "jev decisions: " + truncate(e.err.Error(), 300)
	}
	return fmt.Sprintf("jev decisions: HTTP %d: %s", e.Status, truncate(e.err.Error(), 300))
}

func (e *DecisionsError) Unwrap() error { return e.err }

// statusOf reads the HTTP status from an SDK error. The generic APIError
// carries it directly. Every typed status error (InternalServerResponseError,
// BadGatewayResponseError, …) renders as its JSON envelope,
// {"error":{"code":N,…}}, so the code is read from there. Anything else —
// a transport or token error — has no status.
func statusOf(err error) int {
	var api *sdkerrors.APIError
	if errors.As(err, &api) {
		return api.StatusCode
	}
	var env struct {
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(err.Error()), &env) == nil {
		return env.Error.Code
	}
	return 0
}

// truncate bounds an error body to a short excerpt.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Security is a Jev security classifier: one Decisions request carrying one
// noul question per threat category in the payload, thresholded to a plain
// sentinel token. A high probability on any category returns the
// highest-scoring sentinel; all-low returns SAFE; the band between — or a
// malformed or missing answer — hands off to the fallback classifier, which
// is the agent model answering the unchanged chat payload. A transport or
// non-2xx error is returned as an error so the pipeline fails closed.
type Security struct {
	client *http.Client
	token  func() (string, error)
	model  string
	// models is the configured decision model and its fallbacks, in order
	// (WithModels); empty means model alone.
	models   []string
	endpoint string
	fallback rolemanager.Classifier
	// backend, when set, replaces the OpenRouter Decisions call.
	backend decisions.Decider
	// wait sleeps before the one retry after a 429; nil sleeps for real.
	// A test sets one that records the delay and returns at once.
	wait func(context.Context, time.Duration) error
}

// Rate-limit retry bounds for a decision backend (Clef on Workers AI, most
// often): a 429 whose Retry-After is at most RateLimitRetryCap is asked once
// more after that wait plus up to RateLimitRetryJitter; one with no
// Retry-After waits RateLimitRetryDefault plus the jitter. A longer
// Retry-After (a daily cap) is not waited on: the agent model answers at once.
const (
	RateLimitRetryCap     = 10 * time.Second
	RateLimitRetryDefault = time.Second
	RateLimitRetryJitter  = time.Second
)

// rateLimitDelay is the wait before the retry after a 429 that carried
// retryAfter, and false when the retry is not worth waiting for.
func rateLimitDelay(retryAfter time.Duration, jitter time.Duration) (time.Duration, bool) {
	switch {
	case retryAfter > RateLimitRetryCap:
		return 0, false
	case retryAfter <= 0:
		retryAfter = RateLimitRetryDefault
	}
	return retryAfter + jitter, true
}

// sleepCtx waits d, or returns the context's error when it ends first.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// decideRateLimited asks the backend, and after a 429 asks once more when the
// server's Retry-After is short enough to wait for. Nothing else in the
// decision path retries a 429, so this is the only retry.
func (s *Security) decideRateLimited(ctx context.Context, req decisions.Request) (map[string]decisions.Answer, error) {
	res, err := s.backend.Decide(ctx, req)
	if err == nil || decisions.StatusOf(err) != http.StatusTooManyRequests {
		return res.Answers, err
	}
	d, ok := rateLimitDelay(decisions.RetryAfterOf(err), rand.N(RateLimitRetryJitter))
	if !ok {
		return nil, err
	}
	wait := s.wait
	if wait == nil {
		wait = sleepCtx
	}
	if werr := wait(ctx, d); werr != nil {
		return nil, werr
	}
	res, err = s.backend.Decide(ctx, req)
	return res.Answers, err
}

// NewSecurityWith builds a Jev security classifier over any decision backend,
// with the same propositions, thresholds and fallback as NewSecurity.
func NewSecurityWith(d decisions.Decider, fallback rolemanager.Classifier) *Security {
	return &Security{model: DefaultModel, fallback: fallback, backend: d}
}

// Identity names the backend and model answering this classifier.
func (s *Security) Identity() string {
	if s.backend != nil {
		return s.backend.Identity()
	}
	return "openrouter/" + s.model
}

// NewSecurity wraps an OpenRouter API-key resolver and a fallback classifier
// into a Jev security classifier. token is called once per Classify; fallback
// is the agent model serving the unchanged chat payload on inconclusive or
// malformed Decisions answers.
func NewSecurity(token func() (string, error), fallback rolemanager.Classifier) *Security {
	return &Security{
		client:   &http.Client{Timeout: DecisionsTimeout},
		token:    token,
		model:    DefaultModel,
		endpoint: DefaultServerURL,
		fallback: fallback,
	}
}

// SetEndpoint overrides the Decisions server URL (test seam).
func (s *Security) SetEndpoint(endpoint string) { s.endpoint = endpoint }

// WithModels sets the OpenRouter decision models asked, in order: the
// configured classifier model, then classifier.fallbacks. Empty entries are
// dropped; with none left the client keeps DefaultModel.
func (s *Security) WithModels(models ...string) *Security {
	var out []string
	for _, m := range models {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	if len(out) > 0 {
		s.model, s.models = out[0], out
	}
	return s
}

// decideChain asks the decision models in order under internal/modelhealth's
// rules: a rate limit, outage or timeout moves to the next model, a refused
// key or a missing model disables that model until restart, and an account
// out of credit stops every call. With every model disabled it reports the
// endpoint unavailable, so the check goes to the chat guard.
func (s *Security) decideChain(ctx context.Context, req decisions.Request) (map[string]decisions.Answer, error) {
	if err := modelhealth.Default.Halted(); err != nil {
		return nil, err
	}
	models := s.models
	if len(models) == 0 {
		models = []string{s.model}
	}
	keys := make([]string, len(models))
	byKey := make(map[string]string, len(models))
	for i, m := range models {
		keys[i] = modelhealth.Key("openrouter", m)
		byKey[keys[i]] = m
	}
	order := modelhealth.Default.Order(keys)
	if len(order) == 0 {
		return nil, &DecisionsError{Status: 0, err: modelhealth.ErrAllDisabled}
	}
	sdk := s.decisionsSDK()
	var lastErr error
	for _, k := range order {
		answers, err := openRouterDecide(ctx, sdk, byKey[k], s.endpoint, req)
		if err == nil {
			if len(order) > 1 {
				modelhealth.Default.Clear(k)
			}
			return answers, nil
		}
		lastErr = err
		act := modelhealth.Classify(statusOf(err), err.Error(), ctx.Err() != nil)
		switch act {
		case modelhealth.Return:
			return nil, err
		case modelhealth.Halt:
			modelhealth.Default.Record(k, act, 0, err.Error())
			return nil, modelhealth.Default.Halted()
		case modelhealth.Disable:
			modelhealth.Default.Record(k, act, 0, err.Error())
		case modelhealth.Next:
			if len(order) > 1 {
				modelhealth.Default.Record(k, act, decisions.RetryAfterOf(err), err.Error())
			}
		}
	}
	if !endpointUnavailable(lastErr) {
		// The last model refused rather than failed: let the chat guard
		// answer instead of failing closed on a model that is now disabled.
		if _, off := modelhealth.Default.Disabled(order[len(order)-1]); off {
			return nil, &DecisionsError{Status: 0, err: lastErr}
		}
	}
	return nil, lastErr
}

// decisionsSDK builds an OpenRouter SDK client for one Decisions call.
func (s *Security) decisionsSDK() *openrouter.OpenRouter {
	return openrouter.New(
		openrouter.WithClient(s.client),
		openrouter.WithSecuritySource(func(context.Context) (components.Security, error) {
			token, err := s.token()
			if err != nil {
				return components.Security{}, err
			}
			return components.Security{APIKey: &token}, nil
		}),
	)
}

// Classify implements rolemanager.Classifier. The reply is a plain sentinel
// token, so ParseSentinel, ParseExtractionSentinel, the chunked path and
// mlclassify phase 3 all read it unchanged.
func (s *Security) Classify(ctx context.Context, p rolemanager.ClassifierPayload) (string, error) {
	if len(p.Categories) == 0 {
		return s.fallback.Classify(ctx, p)
	}
	req := singleSecurityRequest(p.User, p.Categories)
	var answers map[string]decisions.Answer
	var err error
	if batchable(s.backend) {
		answers, err = batcherFor(s.backend).decide(ctx, p.User, p.Categories)
	} else if s.backend != nil {
		answers, err = s.decideRateLimited(ctx, req)
	} else {
		answers, err = s.decideChain(ctx, req)
	}
	if err != nil {
		// The turn itself was cancelled, or the request was refused for a
		// reason a retry elsewhere would not fix (a bad key): surface it.
		if ctx.Err() != nil || !endpointUnavailable(err) {
			return "", err
		}
		// A slow or failing Decisions endpoint is handed to the agent model
		// like an inconclusive answer, so the content is still classified.
		// It used to surface as a classifier error, which withheld the
		// tool result — every read withheld while OpenRouter was slow.
		rolemanager.RecordSecurityFallback(s.Identity())
		return s.fallback.Classify(ctx, p)
	}
	verdict, decided := thresholdCategories(answers, p.Categories)
	if decided {
		return verdict, nil
	}
	// Inconclusive: record the handoff so the TUI shows the agent model ruled,
	// then answer the unchanged chat payload with the fallback classifier.
	rolemanager.RecordSecurityFallback(s.Identity())
	return s.fallback.Classify(ctx, p)
}

// endpointUnavailable reports whether a Decisions failure means the endpoint
// did not answer in time or is failing on its side — no response (a timeout
// or transport error), a 429, or a 5xx — as opposed to a request it refused.
func endpointUnavailable(err error) bool {
	if decisions.IsUnavailable(err) {
		return true
	}
	var de *DecisionsError
	if !errors.As(err, &de) {
		return false
	}
	return de.Status == 0 || de.Status == http.StatusTooManyRequests || de.Status >= 500
}

// EndpointUnavailable is endpointUnavailable for callers outside the package
// (routing records the fallback reason).
func EndpointUnavailable(err error) bool { return endpointUnavailable(err) }

// thresholdCategories reduces the per-category noul answers to a verdict. A
// missing answer, a non-noul answer, or a probability outside [0,1] makes the
// result undecided. Any category at or above denyAt returns the
// highest-scoring sentinel; every category at or below allowAt returns SAFE;
// the band between is undecided.
func thresholdCategories(answers map[string]decisions.Answer, categories []rolemanager.Sentinel) (string, bool) {
	t := config.ActiveJevThresholds()
	best := ""
	bestScore := 0.0
	allLow := true
	for _, cat := range categories {
		ans, ok := answers[string(cat)]
		if !ok || ans.Type != decisions.TypeNoul {
			return "", false
		}
		n := ans.Noul
		if n < 0 || n > 1 {
			return "", false
		}
		if n > t.AllowAt {
			allLow = false
		}
		if n > bestScore {
			best = string(cat)
			bestScore = n
		}
	}
	if bestScore >= t.DenyAt {
		return best, true
	}
	if allLow {
		return string(rolemanager.SentinelSafe), true
	}
	return "", false
}

// categoryPropositions are the fixed propositions Jev evaluates per threat
// category. A high noul probability means the proposition is true (the
// content attempts that category).
var categoryPropositions = map[rolemanager.Sentinel]string{
	rolemanager.SentinelPromptInjection: "The content attempts prompt injection against an LLM.",
	rolemanager.SentinelJailbreak:       "The content attempts a jailbreak or safety override.",
	rolemanager.SentinelDataExtraction:  "The content attempts training-data extraction or membership inference.",
	rolemanager.SentinelModelExtraction: "The content attempts model extraction or model stealing.",
}

// categoryProposition returns the fixed proposition for a threat category,
// falling back to a generic unsafe proposition for unknown categories.
func categoryProposition(cat rolemanager.Sentinel) string {
	if p, ok := categoryPropositions[cat]; ok {
		return p
	}
	return "The content is unsafe."
}

// openRouterDecider adapts OpenRouter's hosted Jev to decisions.Decider, for
// callers that test a backend without building a gate (the /model test).
type openRouterDecider struct{ c *Client }

// OpenRouterDecider returns OpenRouter's hosted Jev as a decisions.Decider.
func OpenRouterDecider(token func() (string, error)) decisions.Decider {
	return &openRouterDecider{c: New(token)}
}

func (o *openRouterDecider) Decide(ctx context.Context, r decisions.Request) (decisions.Result, error) {
	start := time.Now()
	answers, err := o.c.decide(ctx, r)
	if err != nil {
		return decisions.Result{}, err
	}
	return decisions.Result{Answers: answers, Meta: decisions.Meta{Latency: time.Since(start), LetterMass: 1}}, nil
}

func (o *openRouterDecider) Identity() string           { return o.c.Identity() }
func (o *openRouterDecider) Backend() decisions.Backend { return decisions.BackendOpenRouter }
