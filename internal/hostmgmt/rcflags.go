package hostmgmt

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// A relaunch's flags outlive the daemon: rc_restart writes the flags it
// changed to rc-flags.json in rc's state dir (unless its persist param is
// "false"), and `belai rc` applies each saved flag its own command line does
// not set. So a start by hand, at login or by Keleustes keeps what a console
// chose, and a flag typed on the command line still wins.
// `belai rc --reset-flags` removes the file.

// RCFlagsFile is the saved flags' file name in rc's state dir.
const RCFlagsFile = "rc-flags.json"

// RCFlagsPath is the saved flags' file under the belai home
// (config.GlobalDir).
func RCFlagsPath(home string) string {
	return filepath.Join(home, "rc", RCFlagsFile)
}

// LoadRCFlags reads the saved flags, by rc_restart param name. It keeps only
// the relaunch params with a value their check takes, so a hand-edited file
// cannot set anything a relaunch could not. A missing file is no flags.
func LoadRCFlags(home string) (map[string]string, error) {
	b, err := os.ReadFile(RCFlagsPath(home)) // nosec GOSEC-G304 -- rc's own state file under the belai home
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var raw map[string]string
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, f := range relaunchFlags {
		v, ok := raw[f.param]
		if !ok {
			continue
		}
		if v, err := f.check(nil, v); err == nil {
			out[f.param] = v
		}
	}
	return out, nil
}

// saveRCFlags merges set into the saved flags.
func saveRCFlags(home string, set map[string]string) error {
	saved, err := LoadRCFlags(home)
	if err != nil || saved == nil {
		saved = map[string]string{}
	}
	for k, v := range set {
		saved[k] = v
	}
	b, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		return err
	}
	p := RCFlagsPath(home)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(p+".tmp", append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

// ResetRCFlags removes the saved flags; rc starts with its command line only.
func ResetRCFlags(home string) error {
	err := os.Remove(RCFlagsPath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// RCFlag is one saved flag as `belai rc` sets it: its flag name and value.
type RCFlag struct{ Name, Value string }

// RCFlagArgs turns saved flags into rc flag values, in relaunch order.
func RCFlagArgs(saved map[string]string) []RCFlag {
	var out []RCFlag
	for _, f := range relaunchFlags {
		v, ok := saved[f.param]
		if !ok {
			continue
		}
		if f.flag == "idle" {
			v += "s"
		}
		out = append(out, RCFlag{Name: f.flag, Value: v})
	}
	return out
}

// savedFlags is the saved flags for the inventory; nil when none or unread.
func (m *Manager) savedFlags() map[string]string {
	if m.o.Home == "" {
		return nil
	}
	saved, err := LoadRCFlags(m.o.Home)
	if err != nil {
		m.o.Logf("host management: %s: %v", RCFlagsFile, err)
		return nil
	}
	return saved
}
