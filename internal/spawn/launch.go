package spawn

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/lukaszraczylo/agent-collab/internal/offload"
)

// SpawnEnv names the variable that tells a new session which spawn it is.
const SpawnEnv = "COLLAB_SPAWN"

const (
	configDirEnv     = "CLAUDE_CONFIG_DIR"
	defaultConfigDir = ".claude"
	rexBlockEnv      = "REX_BLOCK"
	tmuxEnv          = "TMUX"
	claudeBinary     = "claude"
	// launchTimeout bounds one call of rex, tmux or ps.
	launchTimeout = 10 * time.Second
)

// ErrNoTerminal means there is no terminal that can open a pane.
var ErrNoTerminal = errors.New("a new session needs a Rex or tmux terminal")

var rexBlockRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_-]*$`)

// unsetEnv is what a new session must not inherit: the parent session's identity and credentials.
var unsetEnv = []string{
	"CLAUDECODE", "CLAUDE_PID", "CLAUDE_EFFORT",
	"CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_CODE_SESSION_ID",
	"CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_CHILD_NOTES_DIR", "CLAUDE_CODE_SESSION_ATTENDED",
	"CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_EXECPATH",
	"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN",
}

// Runner runs one program without a shell and returns its standard output.
type Runner interface {
	Output(ctx context.Context, name string, args ...string) (string, error)
}

// Exec runs real programs.
type Exec struct{}

// Output implements Runner.
func (Exec) Output(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, launchTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output() // #nosec G204 -- fixed program names, argv without a shell
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return string(out), nil
}

// Launcher opens a pane that runs argv in dir, without moving the focus.
type Launcher interface {
	Launch(ctx context.Context, dir string, argv []string) error
}

type pane struct {
	run  Runner
	name string
	args []string // ends with the flag that takes the directory
}

// Launch implements Launcher.
func (p pane) Launch(ctx context.Context, dir string, argv []string) error {
	args := append(append(append([]string{}, p.args...), dir, "--"), argv...)
	if _, err := p.run.Output(ctx, p.name, args...); err != nil {
		return fmt.Errorf("open a pane: %w", err)
	}
	return nil
}

// Terminal returns the launcher of the terminal that the caller runs in.
func Terminal(getenv func(string) string, run Runner) (Launcher, error) {
	switch block := getenv(rexBlockEnv); {
	case run == nil:
		return nil, ErrNoTerminal
	// tmux first: a tmux server keeps the REX_BLOCK of the pane that started it.
	case getenv(tmuxEnv) != "":
		return pane{run: run, name: "tmux", args: []string{"split-window", "-d", "-h", "-c"}}, nil
	case rexBlockRe.MatchString(block):
		return pane{run: run, name: "rex", args: []string{"split", "-b", block, "--split=right", "--focus=false", "--cwd"}}, nil
	}
	return nil, ErrNoTerminal
}

// Session is one Claude Code session to start.
type Session struct {
	ConfigDir string // account of the new session
	Home      string
	Token     string
	Prompt    string   // fixed text of collab, never data from another session
	Flags     []string // from Flags
	Allowed   offload.List
}

// Command returns the argv that starts s. It sets the environment through env, because a pane
// does not inherit the environment of the caller.
func Command(s Session) ([]string, error) {
	if err := ValidDir(s.ConfigDir); err != nil {
		return nil, err
	}
	if !s.Allowed.Allows(s.ConfigDir) {
		return nil, offload.ErrNotAllowed
	}
	argv := []string{"env"}
	for _, name := range unsetEnv {
		argv = append(argv, "-u", name)
	}
	isDefault := filepath.Clean(s.ConfigDir) == filepath.Join(s.Home, defaultConfigDir)
	if isDefault {
		argv = append(argv, "-u", configDirEnv)
	}
	if !isDefault {
		argv = append(argv, configDirEnv+"="+s.ConfigDir)
	}
	argv = append(argv, SpawnEnv+"="+s.Token, "CLAUDE_SWITCHER_DISABLE=1", claudeBinary)
	argv = append(argv, s.Flags...)
	// "--" keeps a flag that takes many values, such as --add-dir, from taking the prompt.
	if s.Prompt != "" {
		argv = append(argv, "--", s.Prompt)
	}
	return argv, nil
}

// ValidDir reports whether dir can reach a command as a configuration directory.
func ValidDir(dir string) error {
	if !filepath.IsAbs(dir) || strings.ContainsFunc(dir, unicode.IsControl) {
		return fmt.Errorf("invalid configuration directory %q", dir)
	}
	return nil
}
