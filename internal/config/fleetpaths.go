package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// AgentsDir returns <GlobalDir>/agents, the fleet's state: run/ holds one
// record per worker, logs/ their logs, memory/ each profile's lessons.
func AgentsDir() (string, error) {
	dir, err := GlobalDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "agents"), nil
}

// WorktreesDir returns where fleet workers create their git worktrees:
// $BELAI_WORKTREES_DIR, else ~/.vulnesis/worktrees.
//
// It is never inside a repository (a worktree there would sit inside the
// main session's root and its .vulnesis project directory), and never under
// the global state directory, which the OS sandbox hides from every command
// — a worker's Bash could not see its own worktree.
func WorktreesDir() (string, error) {
	dir := os.Getenv("BELAI_WORKTREES_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("locate home dir: %w", err)
		}
		dir = filepath.Join(home, ".vulnesis", "worktrees")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if gd, err := GlobalDir(); err == nil {
		if g, err := filepath.Abs(gd); err == nil && within(g, abs) {
			return "", errors.New("the worktrees directory must not be inside Belai's state directory: the OS sandbox hides it")
		}
	}
	return abs, nil
}

// WorktreeStateDir returns where the records of the worktrees the harness made
// for one project are kept: <AgentsDir>/worktrees/<projectKey>. projectKey is
// kanban.ProjectFor's key, a hex digest; anything else is refused so the
// path cannot leave the directory. The records are facts the harness wrote (ids,
// branch, base commit, times), never worktree contents. Like the rest of the
// state directory the OS sandbox hides it from every command.
func WorktreeStateDir(projectKey string) (string, error) {
	if !plainStateName(projectKey) {
		return "", fmt.Errorf("%q is not a project key", projectKey)
	}
	dir, err := AgentsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "worktrees", projectKey), nil
}

// CandidatesPath returns the file that records one worker's best-of-N
// candidate attempts for the card it holds: <AgentsDir>/candidates/<id>.json
// (internal/fleet/candidates.go). It holds item and branch identifiers and
// integers the harness measured, never text a model wrote. Like the rest of the
// state directory the OS sandbox hides it from every command. workerID must
// have a worker id's shape (lowercase letters, digits and hyphens, at most 64,
// the check fleet.ValidID makes; config cannot import fleet), so the path
// cannot leave the directory.
func CandidatesPath(workerID string) (string, error) {
	if !validWorkerID(workerID) {
		return "", fmt.Errorf("%q is not a worker id", workerID)
	}
	dir, err := AgentsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "candidates", workerID+".json"), nil
}

func validWorkerID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// within reports whether path is dir or below it.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// KnowledgeDir returns <GlobalDir>/knowledge, where the retrieval indexes of
// agent profiles and projects are kept (docs/knowledge.md). It holds document
// text, so like the rest of the state directory the OS sandbox hides it from
// every command.
func KnowledgeDir() (string, error) {
	dir, err := GlobalDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "knowledge"), nil
}

// RunCapsDir returns <GlobalDir>/run_caps, where the run-cap counters of each
// session are kept so a resumed session carries its spend (docs/run-caps.md).
// It holds numbers only. Like the rest of the state directory the OS sandbox
// hides it from every command.
func RunCapsDir() (string, error) {
	dir, err := GlobalDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "run_caps"), nil
}

// RunCapsFile is the state file of one session: a name made of the session id
// when it is plain identifier characters, or the id's SHA-256 when it holds
// anything else, inside RunCapsDir. The result is checked to stay inside the
// directory.
func RunCapsFile(sessionID string) (string, error) {
	dir, err := RunCapsDir()
	if err != nil {
		return "", err
	}
	if sessionID == "" {
		return "", errors.New("a run-cap state file needs a session id")
	}
	name := sessionID
	if !plainStateName(name) {
		sum := sha256.Sum256([]byte(sessionID))
		name = hex.EncodeToString(sum[:])
	}
	path := filepath.Join(dir, name+".json")
	if !within(dir, path) {
		return "", fmt.Errorf("%q is not a session id", sessionID)
	}
	return path, nil
}

func plainStateName(s string) bool {
	if s == "" || len(s) > 64 || s[0] == '.' {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

// ProfileKnowledgeDir is the directory of one agent profile's index, keyed by
// the profile's id (a lowercase UUID) because a profile can be renamed.
func ProfileKnowledgeDir(profileID string) (string, error) {
	if !validKnowledgeID(profileID) {
		return "", fmt.Errorf("%q is not a profile id", profileID)
	}
	dir, err := KnowledgeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "profiles", profileID), nil
}

// ProfileFilesDir is the directory that holds the files one agent profile
// carries, keyed by the profile's id: what a library install wrote for the
// documents and synced files the profile names (docs/knowledge.md, "A profile's
// own files"). The daemon owns it; nothing in a repository points here. Like the
// rest of the state directory the OS sandbox hides it from every command.
func ProfileFilesDir(profileID string) (string, error) {
	if !validKnowledgeID(profileID) {
		return "", fmt.Errorf("%q is not a profile id", profileID)
	}
	dir, err := GlobalDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "profiles", "files", profileID), nil
}

// ProjectKnowledgeDir is the directory of one project's index, keyed by the
// SHA-256 of the project's cleaned absolute root so the path names no
// directory. root is the trusted repository root, never a worktree.
func ProjectKnowledgeDir(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	dir, err := KnowledgeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "projects", hex.EncodeToString(sum[:])), nil
}

// ProjectSourceDir is the directory of one project's source-tree index
// (docs/knowledge.md, "Source index"), keyed like ProjectKnowledgeDir so the
// path names no directory. It sits beside the project's .vulnesis index, never
// inside the repository, and the OS sandbox hides it with the rest of the state
// directory. root is the trusted repository root, never a worktree.
func ProjectSourceDir(root string) (string, error) {
	dir, err := ProjectKnowledgeDir(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(dir), "source", filepath.Base(dir)), nil
}

func validKnowledgeID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, r := range id {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if r != '-' {
				return false
			}
		case (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f'):
		default:
			return false
		}
	}
	return true
}
