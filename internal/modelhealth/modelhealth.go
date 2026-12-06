// Package modelhealth decides what a failed model call means for the models
// configured after it, and remembers the answer for the life of the process.
//
// Every tier (the main model, the fast tier, the classifier and its decision
// models) is an ordered list: the configured model first, then its fallbacks.
// A call that fails moves along that list according to Classify:
//
//   - Next: a rate limit, an outage, a timeout or a slow answer. The model is
//     cooled for a while (its Retry-After, else DefaultCooldown) and the next
//     model answers; a cooled model is tried again once its cooldown ends.
//   - Disable: the key was refused (401/403) or the model is gone (404/410,
//     or an error that says the model does not exist or was deprecated). The
//     model is left out of every list until belai restarts.
//   - Halt: the account is out of credit (402, or a credit/billing message).
//     Every later call fails at once with ErrOutOfCredit until belai restarts,
//     because another model on the same account would fail the same way.
//
// It is a leaf package so internal/run and the decision clients share one
// registry without an import cycle.
package modelhealth

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Action is what a failure means for the list a model sits in.
type Action int

const (
	// Return ends the call with the error: the request itself is at fault
	// (cancelled, or too long for any model), so another model would not help.
	Return Action = iota
	// Next moves on to the next model and cools this one.
	Next
	// Disable moves on and leaves this model out until restart.
	Disable
	// Halt stops every model call until restart.
	Halt
)

func (a Action) String() string {
	switch a {
	case Next:
		return "next"
	case Disable:
		return "disable"
	case Halt:
		return "halt"
	}
	return "return"
}

// DefaultCooldown is how long a model that failed over with no Retry-After
// is passed over before it is asked again.
const DefaultCooldown = 2 * time.Minute

// DefaultLatency is the default latency threshold: a model that has not
// answered (response headers, or the whole reply for a blocking call) within
// it is treated as unavailable and the next model is asked. It is generous on
// purpose, so a slow reasoning model is not abandoned mid-thought; only a
// model with a fallback after it is ever timed out.
const DefaultLatency = 5 * time.Minute

// ErrOutOfCredit is returned by every model call after a provider reported
// that the account is out of credit.
var ErrOutOfCredit = errors.New("out of credit: model calls are stopped until belai is restarted (top up the provider account, then restart)")

// ErrLatency marks a model that did not answer within the latency threshold.
var ErrLatency = errors.New("model did not answer within the latency threshold")

var (
	creditRE = regexp.MustCompile(`(?i)insufficient.?credits?|no credits|out of credits?|credit balance|credits? (are |is )?(exhausted|depleted|remaining)|insufficient.?(balance|funds|quota)|payment.?required|billing (hard )?limit|exceeded your current quota`)
	authRE   = regexp.MustCompile(`(?i)invalid.?api.?key|invalid_auth|unauthori[sz]ed|authentication (failed|required|error)|no auth credentials|api key (is )?(invalid|missing|revoked|disabled|expired)|user not found`)
	goneRE   = regexp.MustCompile(`(?i)model[^.]{0,80}(not found|does not exist|doesn't exist|not available|unavailable for|deprecated|decommissioned|no longer (available|supported)|has been removed|is not a valid|not supported)|invalid model|unknown model|no endpoints found|no allowed providers|not a valid model id`)
	nextRE   = regexp.MustCompile(`(?i)rate.?limit|too.?many.?requests|throttl|over.?capacity|overloaded|temporarily unavailable|service unavailable|upstream|timeout|timed out|connection (reset|refused)|unexpected EOF|stream error|GOAWAY|no such host|i/o timeout`)
	overflow = regexp.MustCompile(`(?i)context.length|context.too.long|maximum.context|too many tokens|context length exceeded|prompt is too long`)
)

// Classify reads one failed call: its HTTP status (0 when there was none)
// and its error text. cancelled reports that the caller's own context ended,
// which is never a model's fault.
func Classify(status int, msg string, cancelled bool) Action {
	if cancelled {
		return Return
	}
	switch {
	case status == http.StatusPaymentRequired || creditRE.MatchString(msg):
		return Halt
	case status == http.StatusUnauthorized || status == http.StatusForbidden || authRE.MatchString(msg):
		return Disable
	case status == http.StatusNotFound || status == http.StatusGone || goneRE.MatchString(msg):
		return Disable
	case overflow.MatchString(msg):
		// Compaction, not another model, answers a request that is too long.
		return Return
	case status == http.StatusTooManyRequests, status == http.StatusRequestTimeout, status >= 500, nextRE.MatchString(msg):
		return Next
	}
	// Any other refusal (a 400 over a parameter one model rejects, say) is
	// forgiven: the next model may well accept the same request.
	return Next
}

// Registry is the process-wide record of disabled and cooling models and of
// a credit halt.
type Registry struct {
	mu       sync.Mutex
	disabled map[string]string
	cooling  map[string]time.Time
	halted   string
	now      func() time.Time
	// Notify, when set, receives one line per state change, for the session
	// or the log.
	Notify func(string)
}

// Default is the registry every model call consults.
var Default = New()

// New builds an empty registry.
func New() *Registry {
	return &Registry{disabled: map[string]string{}, cooling: map[string]time.Time{}, now: time.Now}
}

// Key names a model in the registry.
func Key(provider, model string) string {
	return strings.ToLower(strings.TrimSpace(provider)) + "/" + strings.TrimSpace(model)
}

func (r *Registry) notify(line string) {
	if r.Notify != nil {
		r.Notify(line)
	}
}

// Halted returns ErrOutOfCredit (wrapped with the provider's reason) once a
// call has reported the account out of credit, and nil before.
func (r *Registry) Halted() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.halted == "" {
		return nil
	}
	return fmt.Errorf("%w (%s)", ErrOutOfCredit, r.halted)
}

// Usable reports whether a model may be asked now: it is neither disabled
// nor cooling.
func (r *Registry) Usable(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, off := r.disabled[key]; off {
		return false
	}
	until, ok := r.cooling[key]
	return !ok || !r.now().Before(until)
}

// Disabled returns why a model was disabled, and false when it is not.
func (r *Registry) Disabled(key string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	why, ok := r.disabled[key]
	return why, ok
}

// Record applies one failure's action to a model.
func (r *Registry) Record(key string, a Action, retryAfter time.Duration, reason string) {
	reason = strings.TrimSpace(reason)
	if len(reason) > 200 {
		reason = reason[:200] + "…"
	}
	r.mu.Lock()
	var line string
	switch a {
	case Halt:
		if r.halted == "" {
			r.halted = key + ": " + reason
			line = "model calls stopped: " + key + " reports the account out of credit; top it up and restart belai"
		}
	case Disable:
		if _, ok := r.disabled[key]; !ok {
			r.disabled[key] = reason
			line = "model disabled until restart: " + key + " (" + reason + ")"
		}
	case Next:
		if retryAfter <= 0 {
			retryAfter = DefaultCooldown
		}
		r.cooling[key] = r.now().Add(retryAfter)
		line = fmt.Sprintf("falling back from %s for %s (%s)", key, retryAfter.Round(time.Second), reason)
	}
	r.mu.Unlock()
	if line != "" {
		r.notify(line)
	}
}

// Order returns the keys a call should try, in order: usable models first in
// their configured order, then cooling ones (soonest back first) so a list
// whose every model is cooling still has something to ask. Disabled models
// are left out; an empty result means every model is disabled.
func (r *Registry) Order(keys []string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	var ready, cooled []string
	for _, k := range keys {
		if _, off := r.disabled[k]; off {
			continue
		}
		if until, ok := r.cooling[k]; ok && now.Before(until) {
			cooled = append(cooled, k)
			continue
		}
		ready = append(ready, k)
	}
	for i := 1; i < len(cooled); i++ {
		for j := i; j > 0 && r.cooling[cooled[j]].Before(r.cooling[cooled[j-1]]); j-- {
			cooled[j], cooled[j-1] = cooled[j-1], cooled[j]
		}
	}
	return append(ready, cooled...)
}

// Clear forgets the cooldown of a model that just answered.
func (r *Registry) Clear(key string) {
	r.mu.Lock()
	delete(r.cooling, key)
	r.mu.Unlock()
}

// ErrAllDisabled is returned when every model in a list has been disabled.
var ErrAllDisabled = errors.New("every configured model for this role is disabled (refused key or model gone); fix the settings and restart belai")
