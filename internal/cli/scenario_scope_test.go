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

func TestScenarioScopeWarnsAboutFileNamePrefix(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	tests := []struct {
		name     string
		args     []string
		wantWarn bool
	}{
		{name: "bad start with a file-name prefix", args: []string{"start", "w1", "--scope", "pkg/a/de"}, wantWarn: true},
		{name: "good start with a new path", args: []string{"start", "w2", "--scope", "newdir/file.go"}},
		{name: "bad scope add with a file-name prefix", args: []string{"scope", "add", "w2", "sha"}, wantWarn: true},
	}
	for _, tt := range tests {
		r := h.mustOK(h.base(tt.args...))
		if tt.wantWarn {
			assert.Contains(t, r.err, "collab: warning: scope prefix", tt.name)
			assert.Contains(t, r.err, "does not cover", tt.name)
		} else {
			assert.NotContains(t, r.err, "warning", tt.name)
		}
	}
}

func TestScenarioScopeProtectedApproval(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.start("a", "pkg/a")

	refused := h.base("scope", "add", "a", ".collab.yaml")
	assert.Equal(t, cli.ExitError, refused.code)
	assert.Contains(t, refused.err, "protected path .collab.yaml: needs coordinator approval: rerun with --allow-protected")

	approved := h.mustOK(h.base("scope", "add", "a", ".collab.yaml", "--allow-protected"))
	assert.Contains(t, approved.out, "pkg/a, .collab.yaml")
	assert.Equal(t, 1, countEvents(h, task.EventProtectApproved))
}

func TestScenarioScopeApproveOnlyOnQueuedTask(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.go": "x\n"})

	plain := h.base("scope", "add", "a")
	assert.Equal(t, cli.ExitError, plain.code, "no prefix and no flag is a usage error")

	rm := h.base("scope", "rm", "a", "pkg/a", "--allow-protected")
	assert.Equal(t, cli.ExitError, rm.code)

	h.mustOK(h.base("scope", "add", "a", "--allow-protected"))

	got, err := registryAt(h).Get("a")
	require.NoError(t, err)
	assert.True(t, got.AllowProtected)
	assert.Equal(t, "queued", string(got.State), "approval does not unsubmit")
	assert.Contains(t, h.mustOK(h.base("status")).out, "a: allow-protected set")
}

func TestScenarioStartAllowProtected(t *testing.T) {
	t.Parallel()
	h := newCollab(t)

	h.mustOK(h.base("start", "a", "--scope", "docs", "--allow-protected"))

	got, err := registryAt(h).Get("a")
	require.NoError(t, err)
	assert.True(t, got.AllowProtected)
	assert.Equal(t, 1, countEvents(h, task.EventProtectApproved))
}

func TestScenarioSubmitOutOfScopeNamesFix(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a")
	h.commitIn(wt, "stray", map[string]string{"docs/x.md": "x\n"})

	r := h.cli(wt, "", "submit")

	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, "changes outside the task scope: docs/x.md (scope: pkg/a); fix: collab scope add a <prefix>, or revert the path")
}

func countEvents(h *harness, event string) int {
	n := 0
	for _, e := range h.journal() {
		if e.Event == event {
			n++
		}
	}
	return n
}
