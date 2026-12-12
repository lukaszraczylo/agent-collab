package cli_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

func TestScenarioScopeAddWidensIntoFreePath(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a")
	newFile := filepath.Join(wt, "docs", "guide.md")
	denied := h.cli(wt, hookInput(newFile), "hook", "pre-write")
	require.Contains(t, denied.out, `"deny"`)

	r := h.mustOK(h.base("scope", "add", "a", "docs"))

	assert.Contains(t, r.out, "pkg/a, docs")
	allowed := h.cli(wt, hookInput(newFile), "hook", "pre-write")
	assert.Equal(t, cli.ExitOK, allowed.code)
	assert.Empty(t, allowed.out, "the next hook call reads the new scope from the registry")
	h.commitIn(wt, "docs", map[string]string{"docs/guide.md": "x\n"})
	h.mustOK(h.cli(wt, "", "submit"))
	last := h.journal()
	assert.Equal(t, task.EventSubmitted, last[len(last)-1].Event)
}

func TestScenarioScopeAddIntoLiveClaimIsRefused(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a")
	h.start("b", "pkg/b")

	r := h.base("scope", "add", "a", "pkg/b/sub")

	assert.Equal(t, cli.ExitError, r.code)
	assert.Empty(t, r.out)
	assert.Contains(t, r.err, `task "b"`)
	denied := h.cli(wt, hookInput(filepath.Join(wt, "pkg", "b", "sub", "x.go")), "hook", "pre-write")
	assert.Contains(t, denied.out, `"deny"`)
}

func TestScenarioScopeRemove(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a", "docs")
	h.commitIn(wt, "work", map[string]string{"docs/x.md": "x\n"})

	touched := h.base("scope", "rm", "a", "docs")
	assert.Equal(t, cli.ExitError, touched.code)
	assert.Contains(t, touched.err, "docs/x.md")

	h.start("c", "pkg/c", "lib")
	h.mustOK(h.base("scope", "rm", "c", "pkg/c"))
	last := h.base("scope", "rm", "c", "lib")
	assert.Equal(t, cli.ExitError, last.code)
	assert.Contains(t, last.err, "at least one")
}

func TestScenarioScopeRemoveFreesClaimAndHook(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a", "docs")

	h.mustOK(h.base("scope", "rm", "a", "docs"))

	denied := h.cli(wt, hookInput(filepath.Join(wt, "docs", "x.md")), "hook", "pre-write")
	assert.Contains(t, denied.out, `"deny"`)
	h.start("b", "docs")
}

func TestScenarioScopeQueuedTaskIsRefused(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.go": "x\n"})

	r := h.base("scope", "add", "a", "docs")

	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, "collab unsubmit")
}

func TestScenarioScopeUsage(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.start("a", "pkg/a")

	for _, args := range [][]string{
		{"scope"}, {"scope", "add"}, {"scope", "add", "a"}, {"scope", "rm", "a"},
		{"scope", "move", "a", "docs"}, {"scope", "add", "a", "../x"},
	} {
		r := h.base(args...)
		assert.Equal(t, cli.ExitError, r.code, args)
		assert.NotEmpty(t, r.err, args)
	}
	assert.Equal(t, cli.ExitOK, h.base("scope", "--help").code)
}
