package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/vulnesis/belai/internal/agent"
	"github.com/vulnesis/belai/internal/firewall"
	"github.com/vulnesis/belai/internal/resilience"
	"github.com/vulnesis/belai/internal/run"
)

// Fault codes: why a worker's item or the worker itself failed, as a fixed
// code the registry, the audit and the crew log can carry. They are derived
// from the error's type, status and the harness's own sentinels, never from
// the text a provider or a model wrote.
const (
	FaultUnavailable = "provider_unavailable" // 5xx, 408, 409
	FaultRateLimit   = "provider_rate_limit"  // 429
	FaultTransport   = "provider_transport"   // reset, timeout, refused
	FaultAuth        = "provider_auth"        // 401, 403
	FaultPolicy      = "provider_policy"      // a model or provider the policy refuses
	FaultQuota       = "provider_quota"       // quota, billing, key
	FaultRejected    = "provider_rejected"    // any other 4xx
	FaultOverflow    = "context_overflow"
	FaultWallBudget  = "wall_budget"
	FaultTokenBudget = "token_budget"
	FaultCostBudget  = "cost_budget"
	FaultLeaseLost   = "lease_lost"
	FaultWithheld    = "withheld"
	FaultWorkspace   = "workspace"
	FaultStalled     = "stalled"
	FaultEvaluator   = "evaluator"
	FaultMaxPasses   = "max_passes"
	FaultIncomplete  = "incomplete"
	FaultError       = "error"
	FaultWorker      = "worker_failed"
	// FaultPoolExhausted ends a crew run: every target in its pool failed,
	// and failed again after the final retry.
	FaultPoolExhausted = "pool_exhausted"
	// FaultSupervisor ends a crew run whose supervisor kept dying: more than
	// MaxSupervisorRestarts in SupervisorRestartWindow.
	FaultSupervisor = "supervisor_failed"
	// FaultClassifierUnavailable is an item the security classifier could
	// not judge (a malformed reply, again after one retry): an outage, so
	// the item goes back uncharged and the worker backs off.
	FaultClassifierUnavailable = "classifier_unavailable"
)

// FaultCodes lists every code, for the control room's filter and the docs.
var FaultCodes = []string{FaultUnavailable, FaultRateLimit, FaultTransport, FaultAuth, FaultPolicy, FaultQuota, FaultRejected,
	FaultOverflow, FaultWallBudget, FaultTokenBudget, FaultCostBudget, FaultLeaseLost, FaultWithheld, FaultWorkspace,
	FaultStalled, FaultEvaluator, FaultMaxPasses, FaultIncomplete, FaultError, FaultWorker, FaultPoolExhausted, FaultSupervisor,
	FaultClassifierUnavailable}

// Fault is a classified failure.
type Fault struct {
	Code string
	// Status is the provider's HTTP status, 0 when there was none.
	Status int
	// Outage is a failure that was the provider's, not the item's: it costs
	// the item no attempt, and enough of them in a row move the worker to a
	// fallback.
	Outage bool
	// Config is a failure only a person can clear: a model or provider the
	// organisation's policy refuses, or a quota an administrator sets that has
	// run out. It costs the item no attempt, and the worker stops instead of
	// claiming another card that would fail the same way.
	Config bool
}

// Budget reports whether the failure is an item budget running out (cost,
// tokens, wall time or passes) rather than something going wrong: a claim
// that made progress before it is continued, not failed.
func (f Fault) Budget() bool {
	switch f.Code {
	case FaultWallBudget, FaultTokenBudget, FaultCostBudget, FaultMaxPasses:
		return true
	}
	return false
}

// providerOutage matches a provider failure that reached the worker only as
// text (wrapped by something that dropped the type).
var providerOutage = regexp.MustCompile(`provider returned (408|409|429|5[0-9][0-9])\b`)

// classifyFault classifies how an item's turn ended. cause is the item
// context's cause; stop the goal loop's stop reason.
func classifyFault(runErr, cause error, stop run.StopReason) Fault {
	switch {
	case errors.Is(cause, errWallBudget):
		return Fault{Code: FaultWallBudget}
	case errors.Is(cause, errTokenBudget):
		return Fault{Code: FaultTokenBudget}
	case errors.Is(cause, errCostBudget):
		return Fault{Code: FaultCostBudget}
	case errors.Is(cause, errLeaseLost):
		return Fault{Code: FaultLeaseLost}
	}
	if runErr != nil {
		return classifyErr(runErr)
	}
	switch stop {
	case run.StopStalled:
		return Fault{Code: FaultStalled}
	case run.StopEvaluator:
		return Fault{Code: FaultEvaluator}
	case run.StopMaxPasses:
		return Fault{Code: FaultMaxPasses}
	case run.StopRunCap:
		// A worker has no run-cap meter (its profile budget ends the claim), so
		// this is not reached today; a claim that ends on a cap is incomplete.
		return Fault{Code: FaultIncomplete}
	}
	return Fault{Code: FaultIncomplete}
}

func classifyErr(err error) Fault {
	var withheld *agent.ItemWithheldError
	if errors.As(err, &withheld) {
		return Fault{Code: FaultWithheld}
	}
	var unavailable *agent.ClassifierUnavailableError
	if errors.As(err, &unavailable) {
		return Fault{Code: FaultClassifierUnavailable, Outage: true}
	}
	// A gateway's configuration refusal outranks the status: a 403 that is the
	// policy denying the model, or a 429 that is a monthly quota, is neither a
	// bad key nor a rate limit.
	if f, ok := configFault(err); ok {
		return f
	}
	var pe *run.ProviderError
	v := (resilience.DefaultClassifier{}).Classify(err)
	if errors.As(err, &pe) && pe.Status != 0 {
		// Quota or billing text outranks the status, a 429 included: it is
		// the account, and waiting will not clear it (docs/resilience.md).
		switch {
		case v.Reason == deniedReason:
			return Fault{Code: FaultQuota, Status: pe.Status}
		case v.Class == resilience.ClassOverflow:
			return Fault{Code: FaultOverflow, Status: pe.Status}
		}
		return faultForStatus(pe.Status)
	}
	switch v.Class {
	case resilience.ClassOverflow:
		return Fault{Code: FaultOverflow}
	case resilience.ClassAborted:
		if errors.Is(err, context.DeadlineExceeded) {
			return Fault{Code: FaultTransport, Outage: true}
		}
		return Fault{Code: FaultError}
	case resilience.ClassRetryable:
		// Retries ran out on a failure that could have cleared.
		if v.RetryAfter == resilience.DefaultRateLimitRetryAfter {
			return Fault{Code: FaultRateLimit, Outage: true}
		}
		return Fault{Code: FaultTransport, Outage: true}
	}
	if v.Reason == deniedReason {
		return Fault{Code: FaultQuota}
	}
	if m := providerOutage.FindStringSubmatch(err.Error()); m != nil {
		var status int
		for _, c := range m[1] {
			status = status*10 + int(c-'0')
		}
		return faultForStatus(status)
	}
	return Fault{Code: FaultError}
}

// providerBody finds a provider failure that reached the worker only as text:
// the status ProviderError.Error writes, followed by the redacted JSON body.
// The body is read as one JSON value from there, so a body over several lines
// or text after it (a wrapper's suffix) does not hide it.
var providerBody = regexp.MustCompile(`provider returned ([1-5][0-9][0-9]): \{`)

// configFault reads the provider's error body with the firewall's refusal
// parser (firewall.ParseRefusal): by the gateway's code, never by text a
// provider or a model wrote.
func configFault(err error) (Fault, bool) {
	var status int
	var body string
	var pe *run.ProviderError
	if errors.As(err, &pe) && pe.Status != 0 {
		status, body = pe.Status, pe.Body
	} else if msg, m := err.Error(), providerBody.FindStringSubmatchIndex(err.Error()); m != nil {
		status, _ = strconv.Atoi(msg[m[2]:m[3]])
		var raw json.RawMessage
		if json.NewDecoder(strings.NewReader(msg[m[1]-1:])).Decode(&raw) != nil {
			return Fault{}, false
		}
		body = string(raw)
	} else {
		return Fault{}, false
	}
	r, ok := firewall.ParseRefusal([]byte(body))
	switch {
	case !ok:
		return Fault{}, false
	case r.Quota:
		return Fault{Code: FaultQuota, Status: status, Config: true}, true
	}
	return Fault{Code: FaultPolicy, Status: status, Config: true}, true
}

// deniedReason is the resilience classifier's verdict on quota, billing and
// key text.
const deniedReason = "provider denied the request"

func faultForStatus(status int) Fault {
	switch {
	case status == http.StatusTooManyRequests:
		return Fault{Code: FaultRateLimit, Status: status, Outage: true}
	case status >= 500, status == http.StatusRequestTimeout, status == http.StatusConflict:
		return Fault{Code: FaultUnavailable, Status: status, Outage: true}
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return Fault{Code: FaultAuth, Status: status}
	}
	return Fault{Code: FaultRejected, Status: status}
}

// transientProviderError reports whether err is the model provider refusing the
// call for its own reasons, which says nothing about the item.
func transientProviderError(err error) bool { return classifyErr(err).Outage }

// EndReason is the session end reason (sessionsync.End*) of a turn that
// failed with err: the provider's rate limit, quota or key, a budget or a
// timeout when the fault says so, else a plain error.
func EndReason(err error) string {
	if err == nil {
		return ""
	}
	switch classifyErr(err).Code {
	case FaultRateLimit:
		return "rate_limited"
	case FaultQuota:
		return "quota_exceeded"
	case FaultAuth, FaultPolicy:
		return "auth_failed"
	case FaultWallBudget:
		return "timeout"
	case FaultTokenBudget:
		return "budget_exceeded"
	case FaultMaxPasses:
		return "max_turns"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "error"
}
