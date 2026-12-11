package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

func TestStatusShowsBase(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.start("a", "pkg/a")

	r := h.mustOK(h.base("status", "--json"))
	var got struct {
		Tasks []struct{ ID, Base string } `json:"tasks"`
	}
	require.NoError(t, json.Unmarshal([]byte(r.out), &got), r.out)
	require.Len(t, got.Tasks, 1)
	assert.Equal(t, "main", got.Tasks[0].Base)

	r = h.mustOK(h.base("status"))
	assert.Contains(t, r.out, "BASE")
	assert.Regexp(t, `a\s+active\s+\S+\s+\S+\s+main\s`, r.out)
}

func TestRadarUsesRecordedBase(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.start("a", "pkg/a")
	require.NoError(t, os.WriteFile(filepath.Join(h.repo.Dir, ".collab.yaml"), []byte("base: nope\n"), fileMode))

	r := h.base("radar")

	assert.Equal(t, cli.ExitOK, r.code, "stdout: %s\nstderr: %s", r.out, r.err)
}

func TestRadarWithoutLiveTask(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	r := h.mustOK(h.base("radar"))
	assert.Contains(t, r.out, "no conflicting pairs")
}

func TestEditedConfigInWorktreeChangesNothing(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a")
	require.NoError(t, os.WriteFile(filepath.Join(wt, ".collab.yaml"), []byte("base: agent/b\nshared:\n  - other\n"), fileMode))

	assert.Equal(t, cli.ExitDenied, h.cli(wt, "", "check-write", filepath.Join(wt, "other", "y.go")).code)
	h.commitIn(wt, "work", map[string]string{"pkg/a/x.txt": "x\n"})
	h.gitIn(wt, "checkout", "--", ".collab.yaml")
	require.NoError(t, os.WriteFile(filepath.Join(wt, ".collab.yaml"), []byte("base: agent/b\nshared:\n  - other\n"), fileMode))
	require.NoError(t, os.MkdirAll(filepath.Join(wt, "other"), dirMode))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "other", "y.go"), []byte("x\n"), fileMode))
	h.gitIn(wt, "add", "other/y.go")
	assert.Equal(t, cli.ExitDenied, h.cli(wt, "", "check-commit").code)
}

func TestAbandonRefusedDuringLanding(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	unlock, err := registryAt(h).LandLock(t.Context(), false)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, unlock()) })

	r := h.base("abandon", "a")

	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, "a landing is in progress; run abandon again when it finishes")
}
