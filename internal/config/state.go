package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// State persists runtime preferences across sessions.
type State struct {
	// Model is the last-selected (or saved-default) model ID.
	Model string `json:"model,omitempty"`
	// Provider is the last-selected provider name.
	Provider string `json:"provider,omitempty"`
	// Effort is the last-selected effort/thinking level.
	Effort string `json:"effort,omitempty"`
	// LastMode is the last active mode ("agent", "plan", "goal" or "code").
	LastMode string `json:"last_mode,omitempty"`
	// ActivePlan is the currently selected plan name.
	ActivePlan string `json:"active_plan,omitempty"`
	// ActiveGoal is the currently selected goal name.
	ActiveGoal string `json:"active_goal,omitempty"`
	// ActiveProfile is the currently selected agent profile.
	ActiveProfile string `json:"active_profile,omitempty"`
	// ActiveSession is the last active session id, kept up to date by the TUI
	// on every session change (new, compact, resume) and read back by future
	// launches so the last session is addressable through /resume.
	ActiveSession string `json:"active_session,omitempty"`
	// OnboardedAt is when the user finished or skipped the Getting started
	// view (RFC 3339). Empty shows it on the next interactive launch.
	OnboardedAt string `json:"onboarded_at,omitempty"`
}

// LoadState reads ~/.belai/state.json. A missing file yields zero-value
// state with no error.
func LoadState() (State, error) {
	path, err := GlobalStatePath()
	if err != nil {
		return State{}, err
	}
	data, err := os.ReadFile(path) // nosec GOSEC-G304 -- the state file under the belai home dir
	if errors.Is(err, os.ErrNotExist) {
		return State{}, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("read state %s: %w", path, err)
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return State{}, fmt.Errorf("parse state %s: %w", path, err)
	}
	return st, nil
}

// SaveState writes state to ~/.belai/state.json, creating directories as
// needed.
func SaveState(st State) error {
	path, err := GlobalStatePath()
	if err != nil {
		return err
	}
	mode := os.FileMode(0o700)
	if err := os.MkdirAll(filepath.Dir(path), mode); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write state %s: %w", path, err)
	}
	return nil
}

// SelectedModel is the provider and model a session runs on when nothing
// names them: the settings file, then the saved TUI selection (state.json),
// the order the TUI uses. Either may be empty; the caller falls back to the
// environment and the provider's default.
func SelectedModel(s Settings, loadState func() (State, error)) (provider, model string) {
	provider, model = s.Provider, s.Model
	if provider == "" || model == "" {
		if st, err := loadState(); err == nil {
			if provider == "" {
				provider = st.Provider
			}
			if model == "" {
				model = st.Model
			}
		}
	}
	return provider, model
}
