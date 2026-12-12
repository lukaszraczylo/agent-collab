package cli_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

// plainBranch creates branch name from main with one commit of files, using plain git in a scratch worktree.
func (h *harness) plainBranch(name string, files map[string]string) string {
	h.t.Helper()
	scratch := filepath.Join(h.t.TempDir(), "scratch")
	h.gitIn(h.repo.Dir, "worktree", "add", "-b", name, scratch, "main")
	sha := h.commitIn(scratch, name+" work", files)
	h.gitIn(h.repo.Dir, "worktree", "remove", "--force", scratch)
	return sha
}

func (h *harness) adopt(id, ref string, scopes ...string) result {
	h.t.Helper()
	args := []string{"adopt", id, "--branch", ref}
	for _, s := range scopes {
		args = append(args, "--scope", s)
	}
	return h.base(args...)
}

func TestScenarioAdoptSubmitLand(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	tip := h.plainBranch("legacy", map[string]string{"pkg/b/x.txt": "x\n"})
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/y.txt": "y\n"})
	h.mustOK(h.base("land"))

	r := h.mustOK(h.adopt("b", "legacy", "pkg/b"))
	wt := strings.TrimSpace(r.out)
	assert.Equal(t, filepath.Join(h.repo.Dir, ".worktrees", "b"), wt)
	assert.Contains(t, r.err, "collab: adopted b on agent/b from legacy ("+tip[:8]+"), base ")
	assert.Contains(t, r.err, "scope pkg/b")

	h.mustOK(h.cli(wt, "", "sync"))
	h.mustOK(h.cli(wt, "", "submit"))
	land := h.base("land")

	assert.Equal(t, cli.ExitOK, land.code, land.out+land.err)
	assert.Contains(t, land.out, "b: landed")
	assert.Equal(t, "x\n", h.readFile("pkg/b/x.txt"))
	assert.Equal(t, "y\n", h.readFile("pkg/a/y.txt"))
	events := map[string]int{}
	for _, e := range h.journal() {
		if e.Task == "b" {
			events[e.Event]++
		}
	}
	assert.Equal(t, 1, events["adopted"])
	assert.Equal(t, 0, events["started"])
}

func TestScenarioAdoptRevertGuard(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.plainBranch("legacy", map[string]string{"pkg/b/x.txt": "x\n"})
	wtA := h.start("a", "pkg/a")
	h.commitIn(wtA, "a adds lines", map[string]string{"shared.txt": sharedSeed + "a-one\na-two\n"})
	h.mustOK(h.cli(wtA, "", "submit"))
	h.mustOK(h.base("land"))
	landedA := h.mainTip()
	wt := strings.TrimSpace(h.mustOK(h.adopt("b", "legacy", "pkg/b")).out)
	h.mustOK(h.cli(wt, "", "sync"))
	h.commitIn(wt, "b rewrites shared", map[string]string{"shared.txt": sharedSeed})
	h.mustOK(h.cli(wt, "", "submit"))
	before := h.mainTip()

	r := h.base("land")

	assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
	assert.Contains(t, r.out, "b: rejected")
	assert.Contains(t, r.out, "revert-guard")
	assert.Contains(t, r.out, landedA[:7])
	assert.Equal(t, before, h.mainTip())
}

func TestScenarioAdoptRefusals(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.plainBranch("legacy", map[string]string{"pkg/b/x.txt": "x\n", "docs/out.md": "o\n"})
	h.start("a", "pkg/a")

	t.Run("out of scope path", func(t *testing.T) {
		r := h.adopt("b", "legacy", "pkg/b")
		assert.Equal(t, cli.ExitError, r.code)
		assert.Empty(t, r.out)
		assert.Contains(t, r.err, "docs/out.md")
		assert.Empty(t, h.gitIn(h.repo.Dir, "branch", "--list", "agent/b"))
	})
	t.Run("scope held by a live task", func(t *testing.T) {
		r := h.adopt("c", "legacy", "pkg/a", "docs")
		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, `task "a"`)
	})
	t.Run("missing branch flag", func(t *testing.T) {
		r := h.base("adopt", "d", "--scope", "pkg/b")
		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, "--branch")
	})
	t.Run("start still works beside adopt", func(t *testing.T) {
		wt := h.start("e", "pkg/e")
		assert.DirExists(t, wt)
		require.NotEmpty(t, h.gitIn(h.repo.Dir, "branch", "--list", "agent/e"))
	})
}
