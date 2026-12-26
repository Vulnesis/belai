package vulnetixcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/vulnesis/belai/internal/brand"
	"github.com/vulnesis/belai/internal/desktop"
	"github.com/vulnesis/belai/internal/proc"
)

// The RFC 8628 device authorization grant the Vulnetix CLI uses for
// `vulnesis auth login`, served by www.vulnes.is (cli/cmd/auth.go). Belai
// runs the grant itself so the TUI can show the code, then hands the result
// to the CLI, which stays the only writer of its credential store.
const (
	defaultWebURL      = "https://www.vulnes.is"
	devicePath         = "/api/site/v1/cli/device"
	devicePollInterval = 5 * time.Second
	devicePollTimeout  = 5 * time.Minute
	deviceSlowDown     = 5 * time.Second
	deviceRequestLimit = 10 * time.Second
	maxDeviceBody      = 64 << 10
)

// ErrDeviceExpired means the code timed out before the user approved it.
var ErrDeviceExpired = errors.New("the login code expired before it was approved")

// ErrDeviceDenied means the user refused the login in the browser.
var ErrDeviceDenied = errors.New("the login was denied in the browser")

// DeviceGrant is a started device login: the code the user confirms and the
// page they confirm it on. DeviceCode is secret and never shown.
type DeviceGrant struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

// BrowseURL prefers the code-carrying URL so the user does not have to type.
func (g DeviceGrant) BrowseURL() string {
	if g.VerificationURIComplete != "" {
		return g.VerificationURIComplete
	}
	return g.VerificationURI
}

// DeviceLogin runs the device grant against BaseURL (the Vulnetix console).
type DeviceLogin struct {
	// BaseURL is the console origin. Empty means $VULNESIS_WEB_URL, else
	// https://www.vulnes.is, as for the CLI.
	BaseURL string
	// Client makes the requests. Nil means a client with a short timeout.
	Client *http.Client
	// SlowDown is added to the poll interval on slow_down. Zero means 5s.
	SlowDown time.Duration
}

func (d DeviceLogin) base() string {
	if d.BaseURL != "" {
		return strings.TrimRight(brand.URL(d.BaseURL), "/")
	}
	if u := strings.TrimSpace(os.Getenv("VULNESIS_WEB_URL")); u != "" {
		return strings.TrimRight(brand.URL(u), "/")
	}
	return brand.URL(defaultWebURL)
}

func (d DeviceLogin) post(ctx context.Context, path string, body, out any) (int, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base()+devicePath+path, bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	hc := d.Client
	if hc == nil {
		hc = &http.Client{Timeout: deviceRequestLimit}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxDeviceBody)).Decode(out); err != nil {
		return resp.StatusCode, fmt.Errorf("malformed response from the Vulnetix login service: %w", err)
	}
	return resp.StatusCode, nil
}

// Start begins a grant.
func (d DeviceLogin) Start(ctx context.Context) (DeviceGrant, error) {
	var g DeviceGrant
	status, err := d.post(ctx, "/authorize", struct{}{}, &g)
	if err != nil {
		return DeviceGrant{}, fmt.Errorf("could not start the Vulnetix login: %w", err)
	}
	if status != http.StatusOK {
		return DeviceGrant{}, fmt.Errorf("the Vulnetix login was refused (HTTP %d)", status)
	}
	if g.DeviceCode == "" || g.UserCode == "" || g.VerificationURI == "" {
		return DeviceGrant{}, errors.New("incomplete response from the Vulnetix login service")
	}
	if !httpsURL(g.BrowseURL()) {
		return DeviceGrant{}, errors.New("the Vulnetix login service returned a non-https verification page")
	}
	return g, nil
}

// Poll waits for the user to approve g and returns the org id and the API
// key (the hex half of the server's "orgId:hex"). It honours the server's
// interval, backs off on slow_down, and ends at the grant's expiry or ctx.
func (d DeviceLogin) Poll(ctx context.Context, g DeviceGrant) (orgID, apiKey string, err error) {
	return d.pollWith(ctx, g, devicePollInterval)
}

// pollWith is Poll with the fallback interval as a seam for tests.
func (d DeviceLogin) pollWith(ctx context.Context, g DeviceGrant, fallback time.Duration) (orgID, apiKey string, err error) {
	expiry := devicePollTimeout
	if g.ExpiresIn > 0 {
		expiry = time.Duration(g.ExpiresIn) * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, expiry)
	defer cancel()
	interval := fallback
	if g.Interval > 0 {
		interval = time.Duration(g.Interval) * time.Second
	}
	slow := d.SlowDown
	if slow <= 0 {
		slow = deviceSlowDown
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return "", "", ErrDeviceExpired
			}
			return "", "", ctx.Err()
		case <-timer.C:
		}
		var res struct {
			OrgID string `json:"orgId"`
			Key   string `json:"apiKey"` // nosec GOSEC-G117 -- decodes the login service's token response; never marshaled
			Error string `json:"error"`
		}
		status, err := d.post(ctx, "/token", map[string]string{"device_code": g.DeviceCode}, &res)
		if err == nil && status == http.StatusOK && res.OrgID != "" && res.Key != "" {
			org, key, ok := strings.Cut(res.Key, ":")
			if !ok || org != res.OrgID || key == "" {
				return "", "", errors.New("unexpected API key format from the Vulnetix login service")
			}
			return res.OrgID, key, nil
		}
		switch {
		case err != nil:
			// A transport hiccup or malformed body: keep trying until expiry.
		case res.Error == "authorization_pending":
		case res.Error == "slow_down", status == http.StatusTooManyRequests:
			interval += slow
		case res.Error == "expired_token":
			return "", "", ErrDeviceExpired
		case res.Error == "access_denied":
			return "", "", ErrDeviceDenied
		default:
			return "", "", fmt.Errorf("the Vulnetix login failed (HTTP %d)", status)
		}
		timer.Reset(interval)
	}
}

// ErrDevicePending means the grant is not approved yet.
var ErrDevicePending = errors.New("the login has not been approved yet")

// Redeem exchanges the device code of a grant that is already approved for the
// org id and API key, once. A `belai rc` host uses it after the website
// reports its own request approved (the grant was minted for this host's
// principal, so no one types a code anywhere). Poll is for the interactive
// flow, where the approval time is not known.
func (d DeviceLogin) Redeem(ctx context.Context, deviceCode string) (orgID, apiKey string, err error) {
	var res struct {
		OrgID string `json:"orgId"`
		Key   string `json:"apiKey"` // nosec GOSEC-G117 -- decodes the login service's token response; never marshaled
		Error string `json:"error"`
	}
	status, err := d.post(ctx, "/token", map[string]string{"device_code": deviceCode}, &res)
	if err != nil {
		return "", "", err
	}
	if status == http.StatusOK && res.OrgID != "" && res.Key != "" {
		org, key, ok := strings.Cut(res.Key, ":")
		if !ok || org != res.OrgID || key == "" {
			return "", "", errors.New("unexpected API key format from the Vulnetix login service")
		}
		return res.OrgID, key, nil
	}
	switch res.Error {
	case "authorization_pending":
		return "", "", ErrDevicePending
	case "expired_token":
		return "", "", ErrDeviceExpired
	case "access_denied":
		return "", "", ErrDeviceDenied
	}
	return "", "", fmt.Errorf("the Vulnetix login failed (HTTP %d)", status)
}

// saveLoginWaits are the pauses between attempts when the CLI's own check
// refuses a key the login service has only just issued. The Vulnetix API reads
// organisations from a replica and keeps a missing secret for 60 seconds, so a
// key checked the moment the browser approves it can be refused for about a
// minute; `vulnesis auth login` run by hand is slower and rarely sees it. The
// waits add up to 95 seconds, past that window. A var so tests can shrink it.
var saveLoginWaits = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second}

// saveLoginTimeout caps one `vulnesis auth login` run. The CLI's own check
// retries a 503 and allows 30 seconds a request, more than DefaultTimeout.
const saveLoginTimeout = 60 * time.Second

// ErrLoginNotAccepted means the browser approved the login but the Vulnetix
// API still refused the key it issued after every retry. The wrapped text says
// what the CLI reported.
var ErrLoginNotAccepted = errors.New("the browser approved the login, but the Vulnetix API has not accepted the new key yet")

// SaveLogin hands an org id and API key to `vulnesis auth login
// --noninteractive --store home`, so the CLI writes its own credential file.
// The key travels in the child's environment only, never its argv, where
// other local users could read it from the process list.
//
// The CLI tests the key before it saves it. When that test refuses the key or
// the run times out, SaveLogin tries again after each of saveLoginWaits,
// calling onRetry (when not nil) before each pause, and returns an error
// wrapping ErrLoginNotAccepted if the key is still refused. Any other failure
// is returned at once.
func (c CLI) SaveLogin(ctx context.Context, orgID, apiKey string, onRetry ...func()) error {
	env := []string{"VULNESIS_ORG_ID=" + orgID, "VULNESIS_API_KEY=" + apiKey}
	for _, e := range probeEnv() {
		k, _, _ := strings.Cut(e, "=")
		switch k {
		case "VULNESIS_ORG_ID", "VULNESIS_API_KEY", "VULNESIS_API_TOKEN",
			"VULNETIX_ORG_ID", "VULNETIX_API_KEY", "VULNETIX_API_TOKEN":
		default:
			env = append(env, e)
		}
	}
	c.Env = proc.WithRetiredNames(env)
	if c.Timeout == 0 {
		c.Timeout = saveLoginTimeout
	}
	var reason string
	for attempt := 0; ; attempt++ {
		res, err := c.Exec(ctx, "--disable-memory", "auth", "login", "--noninteractive", "--store", "home")
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reason = loginFailureText(res)
		if !loginRetryable(res) {
			return fmt.Errorf("vulnesis auth login: %s", reason)
		}
		if attempt >= len(saveLoginWaits) {
			break
		}
		for _, f := range onRetry {
			if f != nil {
				f()
			}
		}
		t := time.NewTimer(saveLoginWaits[attempt])
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	return fmt.Errorf("%w (vulnesis auth login: %s) · choose log in again in a minute, or run vulnesis auth login in a terminal and then /welcome", ErrLoginNotAccepted, reason)
}

// loginFailureText is the end of what a failed `vulnesis auth login` printed,
// on one line and at most 300 bytes.
func loginFailureText(res Result) string {
	msg := strings.TrimSpace(ansi.Strip(res.Stderr + "\n" + res.Stdout))
	if res.TimedOut {
		msg = strings.TrimSpace(msg + " (timed out)")
	}
	if len(msg) > 300 {
		msg = msg[len(msg)-300:]
	}
	return strings.Join(strings.Fields(msg), " ")
}

// loginRetryable reports whether a failed run is the CLI's key check refusing
// or not finishing, which a fresh key can outlast, rather than a bad argument
// or a credential store that cannot be written.
func loginRetryable(res Result) bool {
	if res.TimedOut {
		return true
	}
	return strings.Contains(strings.ToLower(res.Stderr+"\n"+res.Stdout), "authentication test failed")
}

// httpsURL reports whether raw is an absolute https URL.
func httpsURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

// NoDesktopError means no browser was opened because this process is not at a
// person's screen (a detached or headless run, an SSH session, a CI job). The
// caller shows or sends the URL instead.
type NoDesktopError struct{ Reason string }

func (e *NoDesktopError) Error() string { return "not opening a browser: " + e.Reason }

// openEnv and startOpener are the seams tests replace.
var (
	openEnv     = desktop.SystemEnv
	startOpener = func(name string, args ...string) error {
		cmd := exec.Command(name, args...) // nosec GOSEC-G204 -- desktop URL opener with an https URL checked by httpsURL
		cmd.Stdout, cmd.Stderr = nil, nil
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
		return nil
	}
)

// OpenBrowser opens an https URL in the user's browser with a fixed argv.
// Anything but an absolute https URL is refused, and so is a process that is
// not at a person's screen (internal/desktop): that returns *NoDesktopError
// without starting anything.
func OpenBrowser(raw string) error {
	if !httpsURL(raw) {
		return errors.New("refusing to open a non-https URL")
	}
	if ok, reason := openEnv().CanOpenBrowser(); !ok {
		return &NoDesktopError{Reason: reason}
	}
	switch runtime.GOOS {
	case "darwin":
		return startOpener("open", raw)
	case "windows":
		return startOpener("rundll32", "url.dll,FileProtocolHandler", raw)
	default:
		return startOpener("xdg-open", raw)
	}
}
