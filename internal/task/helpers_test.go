package task_test

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

const (
	baseConfig = "shared:\n  - go.mod\ngenerated:\n  - path: gen/out.txt\n    regenerate: \"true\"\n"
	gitignore  = "bin/\n"
	dirMode    = 0o750
	fileMode   = 0o600
)

var (
	epoch    = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	queuedAt = epoch.Add(time.Hour)
)

type fixture struct {
	*testrepo.Repo
	Reg    *registry.FS
	Common string
	Deps   task.Deps
	ticks  atomic.Int64
}

// newPlain returns a repository with no .collab.yaml.
func newPlain(t *testing.T) *fixture {
	t.Helper()
	r := testrepo.New(t)
	common := filepath.Join(r.Dir, ".git")
	f := &fixture{Repo: r, Common: common}
	f.Reg = registry.NewFS(common)
	f.Reg.Now = func() time.Time { return epoch.Add(time.Duration(f.ticks.Add(1)) * time.Second) }
	f.Deps = task.Deps{Git: r.Git, Reg: testrepo.Patient{FS: f.Reg}, Now: func() time.Time { return queuedAt }}
	return f
}

// newFixture returns a collab-enabled repository whose base config is cfg.
func newFixture(t *testing.T, cfg string) *fixture {
	t.Helper()
	f := newPlain(t)
	f.Write(".collab.yaml", cfg)
	f.Write(".gitignore", gitignore)
	f.Write("f.txt", "one\n")
	f.Commit("collab config", ".collab.yaml", ".gitignore", "f.txt")
	return f
}

func (f *fixture) start(t *testing.T, id string, scope ...string) registry.Task {
	t.Helper()
	got, err := task.Start(context.Background(), f.Deps, f.Dir, task.StartInput{ID: id, Owner: "tester", Scope: scope})
	require.NoError(t, err)
	return got
}

// commitIn writes files (rel -> content) in dir and commits exactly those paths.
func (f *fixture) commitIn(t *testing.T, dir, msg string, files map[string]string) string {
	t.Helper()
	paths := make([]string, 0, len(files))
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), dirMode))
		require.NoError(t, os.WriteFile(full, []byte(content), fileMode))
		paths = append(paths, rel)
	}
	f.RunIn(dir, append([]string{"add", "-A", "--"}, paths...)...)
	f.RunIn(dir, "commit", "-m", msg)
	return f.RunIn(dir, "rev-parse", "HEAD")
}

func (f *fixture) entries(t *testing.T) []registry.Entry {
	t.Helper()
	got, err := f.Reg.Entries()
	require.NoError(t, err)
	return got
}

func (f *fixture) get(t *testing.T, id string) registry.Task {
	t.Helper()
	got, err := f.Reg.Get(id)
	require.NoError(t, err)
	return got
}

func (f *fixture) put(t *testing.T, tk registry.Task) {
	t.Helper()
	require.NoError(t, f.Reg.Put(tk))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- test paths live under t.TempDir
	require.NoError(t, err)
	return string(data)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
