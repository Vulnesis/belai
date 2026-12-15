package hostmgmt

import (
	"fmt"
	"strconv"
	"strings"
)

// rc_restart can relaunch the daemon with different flags: a Keleustes
// console at the provision gate turns the web gates on or off and changes
// the caps, for example to give a host --web-controls before a workflow that
// tests on it. The flags that set the console's own reach (--keleustes-manage,
// --keleustes-shell), the offered directories (--dir) and the WebFetch allow
// list (--allow-private-cidr) are never rewritten.
//
// The change is saved for rc's next start too (rc-flags.json, rcflags.go),
// unless the action's persist param is "false": then it lasts as long as
// this daemon.

// relaunchFlag is one rc flag an rc_restart parameter sets.
type relaunchFlag struct {
	param, flag string
	bool        bool
	check       func(*call, string) (string, error)
}

// relaunchFlags are in the order they are appended to the new argv.
var relaunchFlags = []relaunchFlag{
	{param: "web_controls", flag: "web-controls", bool: true, check: pBool},
	{param: "web_allow_guardrails_off", flag: "web-allow-guardrails-off", bool: true, check: pBool},
	{param: "web_project_settings", flag: "web-project-settings", bool: true, check: pBool},
	{param: "web_shell", flag: "web-shell", bool: true, check: pBool},
	{param: "no_clone", flag: "no-clone", bool: true, check: pBool},
	{param: "max", flag: "max", check: pInt(1, 256)},
	{param: "max_workers", flag: "max-workers", check: pInt(1, 256)},
	{param: "factory_reserved_workers", flag: "factory-reserved-workers", check: pInt(0, 256)},
	{param: "idle_s", flag: "idle", check: pInt(60, 7*24*3600)},
}

// rcValueFlags are belai rc's flags that take a value, so that "-max 3" is
// read as one flag and its value.
var rcValueFlags = map[string]bool{
	"dir": true, "max": true, "max-workers": true, "factory-reserved-workers": true,
	"idle": true, "keleustes-manage": true, "allow-private-cidr": true,
}

// relaunchParamSpecs adds the relaunch parameters to rc_restart's table.
func relaunchParamSpecs(base map[string]param) map[string]param {
	for _, f := range relaunchFlags {
		base[f.param] = param{check: f.check}
	}
	// "false": the new flags are for this relaunch only (rcflags.go).
	base["persist"] = param{check: pBool}
	return base
}

// persists reports whether a relaunch saves its flags for rc's next start.
func persists(p map[string]string) bool {
	return p["persist"] != "false"
}

// flagName reads a flag token: its name and whether it carries "=value".
// It returns "" for a token that is not a flag.
func flagName(a string) (string, bool) {
	if len(a) < 2 || a[0] != '-' || a == "--" {
		return "", false
	}
	n := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
	if i := strings.IndexByte(n, '='); i >= 0 {
		return n[:i], true
	}
	return n, false
}

// relaunchSet is the relaunch parameters an action names.
func relaunchSet(p map[string]string) map[string]string {
	out := map[string]string{}
	for _, f := range relaunchFlags {
		if v, ok := p[f.param]; ok && v != "" {
			out[f.param] = v
		}
	}
	return out
}

// rewriteRCArgs drops every flag set names from args (the daemon's argv
// after "rc") and appends the new values. Any other token is kept as it was.
func rewriteRCArgs(args []string, set map[string]string) []string {
	drop := map[string]bool{}
	for _, f := range relaunchFlags {
		if _, ok := set[f.param]; ok {
			drop[f.flag] = true
		}
	}
	out := make([]string, 0, len(args)+len(set))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			out = append(out, args[i:]...)
			break
		}
		name, inline := flagName(a)
		next := name != "" && rcValueFlags[name] && !inline && i+1 < len(args)
		if drop[name] {
			if next {
				i++
			}
			continue
		}
		out = append(out, a)
		if next {
			i++
			out = append(out, args[i])
		}
	}
	for _, f := range relaunchFlags {
		v, ok := set[f.param]
		switch {
		case !ok:
		case f.bool:
			if v == "true" {
				out = append(out, "--"+f.flag)
			}
		case f.flag == "idle":
			out = append(out, "--idle="+v+"s")
		default:
			out = append(out, "--"+f.flag+"="+v)
		}
	}
	return out
}

// relaunchNotes checks the gates the relaunch leaves and says what changes.
// It returns the refusal reason when the result could not start.
func relaunchNotes(g Gates, set map[string]string, persist bool) ([]string, string) {
	after := func(param string, now bool) bool {
		if v, ok := set[param]; ok {
			return v == "true"
		}
		return now
	}
	controls := after("web_controls", g.WebControls)
	off := after("web_allow_guardrails_off", g.AllowGuardrailsOff)
	if off && !controls {
		return nil, "web_allow_guardrails_off needs web_controls"
	}
	now := map[string]bool{
		"web_controls": g.WebControls, "web_allow_guardrails_off": g.AllowGuardrailsOff,
		"web_project_settings": g.WebProjectSettings, "web_shell": g.WebShell, "no_clone": g.NoClone,
	}
	var notes []string
	for _, f := range relaunchFlags {
		v, ok := set[f.param]
		if !ok {
			continue
		}
		if f.bool {
			was, is := now[f.param], v == "true"
			if was != is {
				notes = append(notes, fmt.Sprintf("--%s %s → %s", f.flag, onOff(was), onOff(is)))
			}
			continue
		}
		if f.flag == "idle" {
			n, _ := strconv.Atoi(v)
			v = strconv.Itoa(n) + "s"
		}
		notes = append(notes, fmt.Sprintf("--%s=%s", f.flag, v))
	}
	switch {
	case len(notes) == 0:
	case persist:
		notes = append(notes, "the new flags are saved for rc's next start ("+RCFlagsFile+"); flags on its command line win, and `belai rc --reset-flags` forgets them")
	default:
		notes = append(notes, "the new flags last as long as this daemon: `belai rc` started again uses its saved and command-line flags")
	}
	return notes, ""
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}
