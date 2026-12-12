package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

const unjournalledText = "1 commit(s) reached the base branch outside collab land; run `collab doctor`"

// directCommit commits on the base checkout with plain git and returns the sha.
func directCommit(h *harness, msg string) string {
	h.t.Helper()
	return h.commitIn(h.repo.Dir, msg, map[string]string{"direct.txt": msg + "\n"})
}

func corruptTaskFile(t *testing.T, h *harness) string {
	t.Helper()
	dir := filepath.Join(h.repo.Dir, ".git", "collab", "tasks")
	require.NoError(t, os.MkdirAll(dir, dirMode))
	bad := filepath.Join(dir, "broken.json")
	require.NoError(t, os.WriteFile(bad, []byte("{not json"), fileMode))
	return bad
}

func TestStatusReportsUnjournalledCommits(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.start("a", "pkg/a")
	sha := directCommit(h, "sneaky")

	t.Run("text line follows the queue", func(t *testing.T) {
		t.Parallel()
		r := h.mustOK(h.base("status"))
		assert.Contains(t, r.out, "queue: empty\n\n"+unjournalledText+"\n")
	})
	t.Run("json lists the commits", func(t *testing.T) {
		t.Parallel()
		r := h.mustOK(h.base("status", "--json"))
		var got struct {
			Commits []struct {
				SHA     string `json:"sha"`
				Subject string `json:"subject"`
				Merge   bool   `json:"merge"`
			} `json:"unjournalled_commits"`
		}
		require.NoError(t, json.Unmarshal([]byte(r.out), &got))
		require.Len(t, got.Commits, 1)
		assert.Equal(t, sha, got.Commits[0].SHA)
		assert.Equal(t, "sneaky", got.Commits[0].Subject)
		assert.False(t, got.Commits[0].Merge)
	})
}

func TestStatusQuietWhenQueueIsClean(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	h.start("b", "pkg/b")
	h.mustOK(h.base("land"))

	r := h.mustOK(h.base("status"))

	assert.NotContains(t, r.out, "outside collab land")
	assert.Empty(t, r.err)
}

func TestLandWarnsAboutUnjournalledCommits(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.start("b", "pkg/b")
	directCommit(h, "sneaky")
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})

	r := h.base("land")

	assert.Equal(t, cli.ExitOK, r.code, r.out+r.err)
	assert.True(t, strings.HasPrefix(r.err, "collab: warning: "+unjournalledText+"\n"), r.err)
	assert.Contains(t, r.out, "a: landed")
}

func TestLandSilentWithoutUnjournalledCommits(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})

	r := h.mustOK(h.base("land"))

	assert.NotContains(t, r.err, "warning")
}

func TestUnreadableTaskFile(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.start("a", "pkg/a")
	bad := corruptTaskFile(t, h)

	t.Run("status warns once and lists the rest", func(t *testing.T) {
		t.Parallel()
		r := h.base("status")
		assert.Equal(t, cli.ExitOK, r.code, r.err)
		assert.Contains(t, r.out, "a  ")
		lines := strings.Split(strings.TrimRight(r.err, "\n"), "\n")
		require.Len(t, lines, 1, r.err)
		assert.True(t, strings.HasPrefix(lines[0], "collab: warning: "), lines[0])
		assert.Contains(t, lines[0], bad)
	})
	t.Run("status json still lists the rest", func(t *testing.T) {
		t.Parallel()
		r := h.base("status", "--json")
		assert.Equal(t, cli.ExitOK, r.code, r.err)
		assert.Contains(t, r.out, `"id": "a"`)
	})
	t.Run("doctor reports the file", func(t *testing.T) {
		t.Parallel()
		r := h.base("doctor")
		assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
		assert.Contains(t, r.out, "task-unreadable: "+bad+": ")
		assert.Contains(t, r.out, "  fix: repair or remove '"+bad+"'\n")
	})
	t.Run("land start and submit fail closed", func(t *testing.T) {
		t.Parallel()
		for _, args := range [][]string{{"land"}, {"start", "c", "--scope", "pkg/c"}, {"submit", "a"}} {
			r := h.base(args...)
			assert.Equal(t, cli.ExitError, r.code, "%v: %s", args, r.out)
		}
	})
}

func TestDoctorReportsUnjournalledCommit(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.start("a", "pkg/a")
	sha := directCommit(h, "sneaky")

	r := h.base("doctor")

	assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
	assert.Contains(t, r.out, "unjournalled-commit: "+sha+": \"sneaky\" reached the base branch outside collab land\n")
	assert.Contains(t, r.out, "  fix: inspect with `git show "+sha+"`; the commit skipped the landing checks\n")
}

func TestDoctorNoteAboutClaudeHook(t *testing.T) {
	t.Parallel()
	const note = "note: collab cannot check the Claude Code PreToolUse hook from here; " +
		"run `collab check-write <path>` in a task worktree to see what it would answer\n"
	t.Run("clean repository keeps exit 0", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		r := h.base("doctor")
		assert.Equal(t, cli.ExitOK, r.code, r.out+r.err)
		assert.Equal(t, "no findings\n"+note, r.out)
	})
	t.Run("the note is not a finding", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		require.NoError(t, os.Remove(filepath.Join(h.repo.Dir, ".git", "hooks", "pre-commit")))
		r := h.base("doctor")
		assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
		assert.Contains(t, r.out, "hook-inactive: ")
		assert.Contains(t, r.out, "  fix: see docs/hooks.md\n")
		assert.Contains(t, r.out, "1 finding(s); collab doctor removes nothing\n"+note)
	})
}
