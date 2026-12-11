package hook_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

const (
	cfgYAML  = "shared:\n  - go.mod\ngenerated:\n  - path: gen/out.txt\n    regenerate: \"true\"\n"
	dirMode  = 0o750
	fileMode = 0o600
)

type env struct {
	*testrepo.Repo
	reg *registry.FS
}

func open(commonDir string) registry.Registry { return registry.NewFS(commonDir) }

// newEnv returns a collab-enabled repository on main.
func newEnv(t *testing.T) *env {
	t.Helper()
	e := newPlain(t)
	e.Write(".collab.yaml", cfgYAML)
	e.Write(".gitignore", "build/\n")
	e.Commit("collab config", ".collab.yaml", ".gitignore")
	return e
}

// newPlain returns a repository without .collab.yaml.
func newPlain(t *testing.T) *env {
	t.Helper()
	r := testrepo.New(t)
	return &env{Repo: r, reg: registry.NewFS(filepath.Join(r.Dir, ".git"))}
}

// task records a task in state live and adds its worktree under .worktrees/<id>.
func (e *env) task(t *testing.T, id string, state registry.State, scope ...string) string {
	t.Helper()
	wt := filepath.Join(e.Dir, ".worktrees", id)
	e.Run("worktree", "add", "-b", "agent/"+id, wt)
	require.NoError(t, e.reg.Put(registry.Task{ID: id, Branch: "agent/" + id, State: state, Scope: scope, Worktree: wt, Base: "main"}))
	return wt
}

// worktree adds a worktree on a new branch, or detached when branch is empty.
func (e *env) worktree(t *testing.T, name, branch string) string {
	t.Helper()
	wt := filepath.Join(e.Dir, ".worktrees", name)
	if branch == "" {
		e.Run("worktree", "add", "--detach", wt)
	} else {
		e.Run("worktree", "add", "-b", branch, wt)
	}
	return wt
}

func (e *env) stage(t *testing.T, dir string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		full := filepath.Join(dir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), dirMode))
		require.NoError(t, os.WriteFile(full, []byte("x\n"), fileMode))
	}
	e.RunIn(dir, append([]string{"add", "--"}, rels...)...)
}

// noGit fails the test when the code under test starts a git process.
type noGit struct{ t *testing.T }

func (n noGit) Run(_ context.Context, dir string, args ...string) (string, error) {
	n.t.Helper()
	n.t.Errorf("unexpected git %v in %s", args, dir)
	return "", os.ErrInvalid
}
