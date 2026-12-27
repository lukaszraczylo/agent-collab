package peers

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

const (
	optInKey   = "collab.peers"
	handoffKey = "collab.handoff"
	// gitUnsetKey is the exit code of git config for a key that has no value.
	gitUnsetKey      = 1
	configDirEnv     = "CLAUDE_CONFIG_DIR"
	defaultConfigDir = ".claude"
	labelIDLen       = 4
	labelBaseLen     = 36 // base, "-" and id part fit labelRe
	fallbackBase     = "session"
)

// ConfigDir returns the configuration directory of the running session.
func ConfigDir(getenv func(string) string) string {
	if dir := getenv(configDirEnv); dir != "" {
		return filepath.Clean(dir)
	}
	return filepath.Join(getenv("HOME"), defaultConfigDir)
}

// OptedIn reports whether the git config of dir lists configDir for peer messages.
func OptedIn(ctx context.Context, git gitx.Runner, dir, configDir string) (bool, error) {
	return listed(ctx, git, dir, optInKey, configDir)
}

// HandoffOptedIn reports whether the git config of dir lists configDir for session handoff.
// Handoff also needs OptedIn, which this does not check.
func HandoffOptedIn(ctx context.Context, git gitx.Runner, dir, configDir string) (bool, error) {
	return listed(ctx, git, dir, handoffKey, configDir)
}

// listed reports whether the multi-value git config key holds configDir.
func listed(ctx context.Context, git gitx.Runner, dir, key, configDir string) (bool, error) {
	out, err := git.Run(ctx, dir, "config", "--get-all", key)
	if gitx.ExitCode(err) == gitUnsetKey {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", key, err)
	}
	want := filepath.Clean(configDir)
	for entry := range strings.SplitSeq(out, "\n") {
		// filepath.Clean turns an empty entry into ".".
		if entry != "" && filepath.Clean(entry) == want {
			return true, nil
		}
	}
	return false, nil
}

// Label names a session after its configuration directory and the start of its id.
func Label(configDir, sessionID string) string {
	base := labelPart(strings.TrimPrefix(filepath.Base(configDir), "."))
	base = base[:min(len(base), labelBaseLen)]
	if base == "" {
		base = fallbackBase
	}
	return base + "-" + labelPart(sessionID[:min(len(sessionID), labelIDLen)])
}

// labelPart lowercases s, replaces other bytes with "-" and drops leading "-".
func labelPart(s string) string {
	b := []byte(strings.ToLower(s))
	for i, c := range b {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			b[i] = '-'
		}
	}
	return strings.TrimLeft(string(b), "-")
}
