package cli_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

func TestScenarioOverlapRefusesSecondTask(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.start("a", "pkg/a")

	r := h.base("start", "b", "--scope", "pkg/a/x.go")

	assert.Equal(t, cli.ExitError, r.code)
	assert.Empty(t, r.out)
	assert.Contains(t, r.err, `task "a"`)
	assert.NoDirExists(t, filepath.Join(h.repo.Dir, ".worktrees", "b"))
	assert.Empty(t, h.gitIn(h.repo.Dir, "branch", "--list", "agent/b"))
}

func TestScenarioTextualConflictThenResolve(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wtA := h.start("a", "pkg/a")
	wtB := h.start("b", "pkg/b")
	h.commitIn(wtA, "a edits shared", map[string]string{"shared.txt": "line1\na-line2\nline3\n"})
	h.mustOK(h.cli(wtA, "", "submit"))
	h.commitIn(wtB, "b edits shared", map[string]string{"shared.txt": "line1\nb-line2\nline3\n"})
	h.mustOK(h.cli(wtB, "", "submit"))
	before := h.mainTip()

	r := h.base("land")

	assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
	assert.Contains(t, r.out, "a: landed")
	assert.Contains(t, r.out, "b: conflict")
	assert.Contains(t, r.out, "for a resolved merge of the base it prints the remedy")
	landed := h.mainTip()
	assert.NotEqual(t, before, landed)
	assert.Contains(t, r.out, "a: landed at "+landed[:8], "the base stopped at the head of a; b moved nothing")
	var afterA string
	for _, e := range h.journal() {
		if e.Event == "landed" && e.Task == "a" {
			afterA = e.Fields["base_after"]
		}
	}
	assert.Equal(t, afterA, h.mainTip(), "the conflict leaves the base where the landing of a put it")

	s := h.cli(wtB, "", "sync")
	assert.Equal(t, cli.ExitIncomplete, s.code, s.out+s.err)
	assert.Contains(t, s.out, "shared.txt")
	assert.Contains(t, s.out, landed[:8])
	assert.Contains(t, s.out, "(task a)")
	assert.Contains(t, s.out, "git rebase --continue")
	assert.Contains(t, s.out, "git add")

	require.NoError(t, os.WriteFile(filepath.Join(wtB, "shared.txt"), []byte("line1\na-line2\nb-line2\nline3\n"), fileMode))
	h.gitIn(wtB, "add", "shared.txt")
	h.gitIn(wtB, "rebase", "--continue")
	h.mustOK(h.cli(wtB, "", "submit"))

	r = h.base("land")

	assert.Equal(t, cli.ExitOK, r.code, r.out+r.err)
	assert.Contains(t, r.out, "b: landed")
	assert.Equal(t, "line1\na-line2\nb-line2\nline3\n", h.readFile("shared.txt"))
}

// workReverted sets up task a landed on shared.txt and task b started before that landing.
func workReverted(t *testing.T) (h *harness, wtB, landedA string) {
	t.Helper()
	h = newCollab(t)
	wtA := h.start("a", "pkg/a")
	wtB = h.start("b", "pkg/b")
	h.commitIn(wtA, "a adds lines", map[string]string{"shared.txt": sharedSeed + "a-one\na-two\n"})
	h.mustOK(h.cli(wtA, "", "submit"))
	h.mustOK(h.base("land"))
	landedA = h.mainTip()
	h.mustOK(h.cli(wtB, "", "sync"))
	return h, wtB, landedA
}

func TestScenarioWorkRevertedIsRejected(t *testing.T) {
	t.Parallel()
	h, wtB, landedA := workReverted(t)
	h.commitIn(wtB, "b rewrites shared", map[string]string{"shared.txt": sharedSeed})
	h.mustOK(h.cli(wtB, "", "submit"))
	before := h.mainTip()

	r := h.base("land")

	assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
	assert.Contains(t, r.out, "b: rejected")
	assert.Contains(t, r.out, "revert-guard")
	assert.Contains(t, r.out, "shared.txt")
	assert.Contains(t, r.out, landedA[:7])
	assert.Equal(t, before, h.mainTip())
}

func TestScenarioWorkRevertedControls(t *testing.T) {
	t.Parallel()
	t.Run("append only lands", func(t *testing.T) {
		t.Parallel()
		h, wtB, _ := workReverted(t)
		h.commitIn(wtB, "b appends", map[string]string{"shared.txt": sharedSeed + "a-one\na-two\nb-one\n"})
		h.mustOK(h.cli(wtB, "", "submit"))
		r := h.base("land")
		assert.Equal(t, cli.ExitOK, r.code, r.out+r.err)
		assert.Contains(t, r.out, "b: landed")
	})
	t.Run("supersedes lands and journals the reason", func(t *testing.T) {
		t.Parallel()
		h, wtB, landedA := workReverted(t)
		h.commitIn(wtB, "b rewrites shared", map[string]string{"shared.txt": sharedSeed})
		h.mustOK(h.cli(wtB, "", "submit"))
		require.Equal(t, cli.ExitIncomplete, h.base("land").code)
		const reason = "a-one and a-two are obsolete"

		h.mustOK(h.cli(wtB, "", "submit", "--supersedes", landedA[:12]+":shared.txt", "--reason", reason))
		r := h.base("land")

		assert.Equal(t, cli.ExitOK, r.code, r.out+r.err)
		assert.Contains(t, r.out, "b: landed")
		var waived []string
		for _, e := range h.journal() {
			if e.Event == "waived" {
				waived = append(waived, e.Fields["reason"])
			}
		}
		assert.Equal(t, []string{reason}, waived)
	})
}

func TestScenarioBrokenAfterCleanMerge(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/def.txt": "def newName\n"})
	h.submitWork("b", "pkg/b", map[string]string{"pkg/b/use.txt": "use oldName\n"})

	r := h.base("land")

	assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
	assert.Contains(t, r.out, "a: landed")
	assert.Contains(t, r.out, "b: rejected")
	assert.Contains(t, r.out, "undefined: oldName")
	gate, err := h.sh.Run(context.Background(), h.repo.Dir, "sh gate.sh")
	require.NoError(t, err)
	assert.Zero(t, gate.Code, gate.Output)
}

func TestScenarioLeftovers(t *testing.T) {
	t.Parallel()
	t.Run("landing leaves only the base checkout", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
		h.mustOK(h.base("land"))

		trees := h.gitIn(h.repo.Dir, "worktree", "list", "--porcelain")
		assert.Equal(t, 1, strings.Count(trees, "worktree "), trees)
		assert.Empty(t, h.gitIn(h.repo.Dir, "branch", "--list", "agent/*"))
		r := h.base("doctor")
		assert.Equal(t, cli.ExitOK, r.code, r.out+r.err)
	})
	t.Run("new ratchet line rejects", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.todo": "x\n"})
		r := h.base("land")
		assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
		assert.Contains(t, r.out, "a: rejected")
		assert.Contains(t, r.out, "ratchet")
		assert.Contains(t, r.out, "pkg/a/x.todo")
	})
	t.Run("added conflict marker rejects", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "<<<<<<< ours\none\n=======\ntwo\n>>>>>>> theirs\n"})
		r := h.base("land")
		assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
		assert.Contains(t, r.out, "a: rejected")
		assert.Contains(t, r.out, "conflict-markers")
	})
	t.Run("edit outside scope is refused at submit", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		wt := h.start("a", "pkg/a")
		h.commitIn(wt, "stray", map[string]string{"other/x.txt": "x\n"})
		r := h.cli(wt, "", "submit")
		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, "outside the task scope")
		assert.Contains(t, r.err, "other/x.txt")
	})
}

func TestScenarioConcurrentLandWait(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	ids := []string{"a", "b", "c"}
	for _, id := range ids {
		h.submitWork(id, "pkg/"+id, map[string]string{"pkg/" + id + "/x.txt": id + "\n"})
	}
	commitsBefore := h.gitIn(h.repo.Dir, "rev-list", "--count", "main")

	var wg sync.WaitGroup
	results := make([]result, 2)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = h.run(context.Background(), h.repo.Dir, "", "land", "--wait")
		}()
	}
	wg.Wait()

	for _, r := range results {
		assert.Equal(t, cli.ExitOK, r.code, r.out+r.err)
	}
	landed := map[string]int{}
	for _, e := range h.journal() {
		if e.Event == "landed" {
			landed[e.Task]++
		}
	}
	assert.Equal(t, map[string]int{"a": 1, "b": 1, "c": 1}, landed)
	assert.Equal(t, "0", h.gitIn(h.repo.Dir, "rev-list", "--merges", "--count", "main"))
	assert.Equal(t, plus(t, commitsBefore, len(ids)), h.gitIn(h.repo.Dir, "rev-list", "--count", "main"))
}

func plus(t *testing.T, n string, add int) string {
	t.Helper()
	v, err := strconv.Atoi(n)
	require.NoError(t, err)
	return strconv.Itoa(v + add)
}

func TestScenarioDefaultOff(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "", nil)
	hookJSON := `{"tool_input":{"file_path":"` + filepath.Join(h.repo.Dir, "README.md") + `"}}`
	tests := []struct {
		name  string
		stdin string
		args  []string
	}{
		{name: "check-write", args: []string{"check-write", filepath.Join(h.repo.Dir, "README.md")}},
		{name: "check-commit", args: []string{"check-commit"}},
		{name: "hook pre-write", stdin: hookJSON, args: []string{"hook", "pre-write"}},
		{name: "radar quiet", args: []string{"radar", "--quiet"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := h.cli(h.repo.Dir, tc.stdin, tc.args...)
			assert.Equal(t, cli.ExitOK, r.code)
			assert.Empty(t, r.out)
			assert.Empty(t, r.err)
		})
	}
	t.Run("start fails with the enable hint", func(t *testing.T) {
		t.Parallel()
		r := h.cli(h.repo.Dir, "", "start", "a", "--scope", "pkg")
		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, "commit a .collab.yaml to the base branch")
		assert.Equal(t, 1, strings.Count(strings.TrimRight(r.err, "\n"), "\n")+1, "one line")
	})
}
