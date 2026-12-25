package config

import "regexp"

// MaxPassEnv bounds vulnetix.pass_env.
const MaxPassEnv = 32

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// PassEnv is vulnetix.pass_env: the names of further environment variables that
// runs of the Vulnesis CLI get. It is read from the user's own settings file
// only, so a repository can never name one. An entry that is no variable name is
// left out, and so is everything after the first MaxPassEnv.
func PassEnv() []string {
	s, err := LoadGlobal()
	if err != nil || s.Vulnetix == nil {
		return nil
	}
	var out []string
	for _, n := range s.Vulnetix.PassEnv {
		if envNameRE.MatchString(n) && len(out) < MaxPassEnv {
			out = append(out, n)
		}
	}
	return out
}
