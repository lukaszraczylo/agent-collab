package leftover_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

const deleteMarker = "\x00delete"

// fixture is a clone whose main tip is the base tip; commit leaves the task branch checked out.
type fixture struct {
	repo *testrepo.Repo
	tip  string
}

func newFixture(t *testing.T, base map[string]string) *fixture {
	t.Helper()
	r := testrepo.New(t)
	paths := make([]string, 0, len(base))
	for p, body := range base {
		r.Write(p, body)
		paths = append(paths, p)
	}
	if len(paths) > 0 {
		r.Commit("base", paths...)
	}
	return &fixture{repo: r, tip: r.Run("rev-parse", "HEAD")}
}

func (f *fixture) commit(files map[string]string) string {
	r := f.repo
	r.Run("checkout", "-q", "-B", "task", f.tip)
	for p, body := range files {
		if body == deleteMarker {
			r.Run("rm", "-q", "--", p)
			continue
		}
		r.Write(p, body)
	}
	r.Run("add", "-A")
	r.Run("commit", "-q", "-m", "task change")
	return r.Run("rev-parse", "HEAD")
}

func (f *fixture) input(head string, task registry.Task, cfg *config.Config) check.Input {
	return check.Input{
		Config: cfg, Dir: f.repo.Dir, CommonDir: f.repo.Dir + "/.git",
		BaseSHA: f.tip, BaseTip: f.tip, Head: head, Task: task,
	}
}

func run(t *testing.T, c check.Check, in check.Input) []check.Finding {
	t.Helper()
	got, err := c.Run(context.Background(), in)
	require.NoError(t, err)
	return got
}
