package cli_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/spawn"
	"github.com/lukaszraczylo/agent-collab/internal/task"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

const (
	dirMode  = 0o750
	fileMode = 0o600

	testUser   = "tester"
	hookScript = "#!/bin/sh\n# collab check-commit\n"
	hookMode   = 0o700

	landLockPoll = 20 * time.Millisecond

	configYAML = `base: main
gates:
  - sh gate.sh
shared:
  - shared.txt
ratchet:
  - find pkg -name '*.todo' | sort
`
	// gateScript fails when a "use X" line has no "def X" line anywhere under pkg.
	gateScript = `for u in $(grep -rhs '^use ' pkg | cut -d' ' -f2); do
  grep -rqs "^def $u\$" pkg || { echo "undefined: $u"; exit 1; }
done
`
	sharedSeed = "line1\nline2\nline3\n"
)

// stepClock returns a new second on every call, so queue order and ages are deterministic.
type stepClock struct{ n atomic.Int64 }

func (c *stepClock) now() time.Time {
	return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(c.n.Add(1)) * time.Second)
}

type result struct {
	out  string
	err  string
	code int
}

// harness runs the CLI in-process against one real fixture repository.
type harness struct {
	t     *testing.T
	repo  *testrepo.Repo
	git   gitx.Runner
	sh    cmdx.Runner
	clock *stepClock
	env   map[string]string
	exec  spawn.System // never a real runner: a test must not open a pane
}

// newHarness creates a repository with cfg committed as .collab.yaml when cfg is not empty.
func newHarness(t *testing.T, cfg string, files map[string]string) *harness {
	t.Helper()
	repo := testrepo.New(t)
	var paths []string
	if cfg != "" {
		repo.Write(".collab.yaml", cfg)
		paths = append(paths, ".collab.yaml")
	}
	for p, c := range files {
		repo.Write(p, c)
		paths = append(paths, p)
	}
	if len(paths) > 0 {
		repo.Commit("seed", paths...)
	}
	if cfg != "" {
		installHook(t, repo)
	}
	env := append(slices.Clone(repo.Env), "GIT_EDITOR=true")
	vars := map[string]string{"USER": testUser, "HOME": t.TempDir()}
	return &harness{
		t: t, repo: repo, git: gitx.Exec{Env: env}, sh: cmdx.Sh{Env: repo.Env},
		clock: &stepClock{}, env: vars, exec: &fakeExec{env: vars},
	}
}

// installHook writes a pre-commit hook that doctor accepts; it runs nothing.
func installHook(t *testing.T, repo *testrepo.Repo) {
	t.Helper()
	path := filepath.Join(repo.Dir, ".git", "hooks", "pre-commit")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), dirMode))
	require.NoError(t, os.WriteFile(path, []byte(hookScript), fileMode))
	require.NoError(t, os.Chmod(path, hookMode)) // #nosec G302 -- the hook must be executable
}

// newCollab creates a collab-enabled repository with the standard seed files.
func newCollab(t *testing.T) *harness {
	t.Helper()
	return newHarness(t, configYAML, map[string]string{
		"gate.sh":       gateScript,
		"shared.txt":    sharedSeed,
		"pkg/.keep":     "",
		"pkg/a/def.txt": "def oldName\n",
	})
}

func (h *harness) cli(dir, stdin string, args ...string) result {
	h.t.Helper()
	return h.run(context.Background(), dir, stdin, args...)
}

// run retries a command that found the land lock busy; see testrepo.LockPatience.
func (h *harness) run(ctx context.Context, dir, stdin string, args ...string) result {
	deadline := time.Now().Add(testrepo.LockPatience)
	for {
		var out, errb bytes.Buffer
		code := cli.Run(ctx, cli.Env{
			Git: h.git, Sh: h.sh, Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb,
			Dir: dir, Getenv: func(k string) string { return h.env[k] }, Now: h.clock.now, Exec: h.exec, PID: collabPID,
		}, args)
		r := result{code: code, out: out.String(), err: errb.String()}
		if !landLockBusy(r) || time.Now().After(deadline) {
			return r
		}
		time.Sleep(landLockPoll)
	}
}

// landLockBusy reports the two refusals that come from a busy land lock, before any change.
func landLockBusy(r result) bool {
	return r.code != cli.ExitOK && (strings.Contains(r.err, "take land lock") && strings.Contains(r.err, registry.ErrBusy.Error()) ||
		strings.Contains(r.err, task.ErrLanding.Error()))
}

// base runs the CLI in the base checkout.
func (h *harness) base(args ...string) result {
	h.t.Helper()
	return h.cli(h.repo.Dir, "", args...)
}

func (h *harness) mustOK(r result) result {
	h.t.Helper()
	require.Equal(h.t, cli.ExitOK, r.code, "stdout: %s\nstderr: %s", r.out, r.err)
	return r
}

// start runs collab start and returns the worktree path printed on stdout.
func (h *harness) start(id string, scopes ...string) string {
	h.t.Helper()
	args := []string{"start", id}
	for _, s := range scopes {
		args = append(args, "--scope", s)
	}
	r := h.mustOK(h.base(args...))
	return strings.TrimSpace(r.out)
}

// commitIn writes files under dir with plain git and commits them.
func (h *harness) commitIn(dir, msg string, files map[string]string) string {
	h.t.Helper()
	paths := make([]string, 0, len(files))
	for p, c := range files {
		full := filepath.Join(dir, p)
		require.NoError(h.t, os.MkdirAll(filepath.Dir(full), dirMode))
		require.NoError(h.t, os.WriteFile(full, []byte(c), fileMode))
		paths = append(paths, p)
	}
	h.gitIn(dir, append([]string{"add", "--"}, paths...)...)
	h.gitIn(dir, "commit", "-m", msg)
	return h.gitIn(dir, "rev-parse", "HEAD")
}

func (h *harness) gitIn(dir string, args ...string) string {
	h.t.Helper()
	out, err := h.git.Run(context.Background(), dir, args...)
	require.NoError(h.t, err, "git %v", args)
	return out
}

func (h *harness) mainTip() string { return h.gitIn(h.repo.Dir, "rev-parse", "main") }

// submitWork starts a task, commits files in its worktree and submits it.
func (h *harness) submitWork(id, scopePath string, files map[string]string) string {
	h.t.Helper()
	wt := h.start(id, scopePath)
	h.commitIn(wt, id+" work", files)
	h.mustOK(h.cli(wt, "", "submit"))
	return wt
}

func (h *harness) journal() []registry.Entry {
	h.t.Helper()
	entries, err := registry.NewFS(filepath.Join(h.repo.Dir, ".git")).Entries()
	require.NoError(h.t, err)
	return entries
}

func (h *harness) readFile(rel string) string {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.repo.Dir, rel)) // #nosec G304 -- test path under a temp repository
	require.NoError(h.t, err)
	return string(data)
}

func registryAt(h *harness) *registry.FS {
	return registry.NewFS(filepath.Join(h.repo.Dir, ".git"))
}
