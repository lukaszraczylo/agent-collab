package cli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func statusInput(dir string) string {
	data, _ := json.Marshal(map[string]any{"workspace": map[string]string{"current_dir": dir}})
	return string(data)
}

// statusline runs the command as Claude Code does: from another directory, with the session directory on stdin.
func (h *harness) statusline(columns int) string {
	h.t.Helper()
	h.env["COLUMNS"] = strconv.Itoa(columns)
	r := h.mustOK(h.cli(h.t.TempDir(), statusInput(h.repo.Dir), "statusline"))
	assert.Empty(h.t, r.err)
	return r.out
}

func (h *harness) setState(id string, state registry.State, detail string) {
	h.t.Helper()
	reg := registryAt(h)
	t, err := reg.Get(id)
	require.NoError(h.t, err)
	t.State, t.Detail, t.QueuedAt = state, detail, h.clock.now()
	require.NoError(h.t, reg.Put(t))
}

func (h *harness) putMarker(c queue.Current) {
	h.t.Helper()
	data, err := json.Marshal(c)
	require.NoError(h.t, err)
	path := queue.CurrentPath(filepath.Join(h.repo.Dir, ".git"))
	require.NoError(h.t, os.MkdirAll(filepath.Dir(path), dirMode))
	require.NoError(h.t, os.WriteFile(path, data, fileMode))
}

// stateFiles returns the content of every file of the collab state.
func (h *harness) stateFiles() map[string]string {
	h.t.Helper()
	out := map[string]string{}
	root := filepath.Join(h.repo.Dir, ".git", "collab")
	require.NoError(h.t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path) // #nosec G304 G122 -- test path under a temp repository
		out[path] = string(data)
		return err
	}))
	return out
}

// terminal is a character device that is not an *os.File, as the stdin of the entry point is.
type terminal struct{ t *testing.T }

func (terminal) Stat() (os.FileInfo, error) { return os.Stat(os.DevNull) }

func (s terminal) Read([]byte) (int, error) {
	s.t.Error("a run in a terminal must not wait for input")
	return 0, io.EOF
}

func TestStatuslineDoesNotReadATerminal(t *testing.T) {
	t.Parallel()
	h := newCollab(t)

	code := cli.Run(context.Background(), cli.Env{Git: h.git, Stdin: terminal{t}, Dir: h.repo.Dir}, []string{"statusline"})

	assert.Equal(t, cli.ExitOK, code)
}

func TestStatuslineSilent(t *testing.T) {
	t.Parallel()
	plain := newHarness(t, "", map[string]string{"a.txt": "a\n"})
	collab := newCollab(t)
	tests := []struct {
		h     *harness
		name  string
		stdin string
	}{
		{plain, "repository without collab", statusInput(plain.repo.Dir)},
		{plain, "no repository", statusInput(t.TempDir())},
		{plain, "missing directory", statusInput("/does/not/exist")},
		{plain, "not json", "}{"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.h.cli(tc.h.repo.Dir, tc.stdin, "statusline")
			assert.Equal(t, result{}, r)
		})
	}
	t.Run("collab repository with nothing to report", func(t *testing.T) {
		r := collab.mustOK(collab.cli(collab.repo.Dir, statusInput(collab.repo.Dir), "statusline"))
		assert.Equal(t, "collab: idle\n", r.out)
	})
}

func TestStatuslineDirectory(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a")
	for name, stdin := range map[string]string{
		"worktree":         statusInput(wt),
		"cwd only":         `{"cwd":"` + h.repo.Dir + `"}`,
		"no input":         "",
		"input not usable": "}{",
	} {
		r := h.mustOK(h.cli(h.repo.Dir, stdin, "statusline"))
		assert.Equal(t, "collab: 1 task\n", r.out, name)
	}
}

func TestStatuslineParts(t *testing.T) {
	t.Parallel()
	h, a, _, _ := handoffSessions(t)
	h.mustOK(a.offer("off"))
	for _, id := range []string{"q1", "q2", "rej", "con"} {
		h.start(id, "pkg/"+id)
	}
	h.setState("q1", registry.StateQueued, "")
	h.setState("q2", registry.StateQueued, "held: touches protected paths x")
	h.setState("rej", registry.StateRejected, "gate failed")
	h.setState("con", registry.StateConflict, "conflict")
	h.putMarker(queue.Current{Task: "q1", Phase: queue.PhaseGates, PID: os.Getpid(), Started: h.clock.now()})
	before := h.stateFiles()

	out := h.statusline(300)

	assert.Regexp(t, `^collab: 1 rejected \| 1 conflict \| 1 held \| landing q1 gates \d+s \| queue 2 \| 1 offer \| 5 tasks \| sessions 3 idle\n$`, out)
	assert.Equal(t, before, h.stateFiles(), "statusline must not change the state")
}

func TestStatuslineStaleAndUnreadable(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.start("a", "pkg/a")
	h.putMarker(queue.Current{Task: "a", Phase: queue.PhaseGates, PID: collabPID, Started: h.clock.now()})
	bad := filepath.Join(h.repo.Dir, ".git", "collab", "tasks", "bad.json")
	require.NoError(t, os.WriteFile(bad, []byte("{"), fileMode))

	assert.Equal(t, "collab: stale landing | 1 unreadable task | 1 task\n", h.statusline(200))
}

func TestStatuslineStripsControlCharacters(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.putMarker(queue.Current{Task: "a\x1b[31m\n\u202eb世", Phase: "gates\r\t", PID: os.Getpid(), Started: h.clock.now()})

	out := h.statusline(200)

	assert.Regexp(t, `^collab: landing a\[31mb gates \d+s\n$`, out)
}

func TestStatuslineFitsOneLine(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	long := strings.Repeat("x", 60)
	for i := range 12 {
		id := fmt.Sprintf("t%d", i)
		h.start(id, "pkg/"+id)
		h.setState(id, []registry.State{registry.StateRejected, registry.StateConflict, registry.StateQueued}[i%3], "")
	}
	h.putMarker(queue.Current{Task: long, Phase: queue.PhaseChecks, PID: os.Getpid(), Started: h.clock.now()})

	for _, columns := range []int{1, 5, 12, 20, 30, 40, 80, 200} {
		out := h.statusline(columns)
		line := strings.TrimSuffix(out, "\n")
		assert.NotContains(t, line, "\n", "columns %d", columns)
		assert.LessOrEqual(t, len([]rune(line)), max(columns-4, 1), "columns %d: %q", columns, line)
	}
	assert.Equal(t, "collab: 4 rejected | 4 conflict …\n", h.statusline(40))

	delete(h.env, "COLUMNS")
	r := h.mustOK(h.cli(h.repo.Dir, "", "statusline"))
	assert.LessOrEqual(t, len([]rune(strings.TrimSuffix(r.out, "\n"))), 76)
}
