package guard_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/guard"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

const (
	baseFile     = "a\nb\nc\nd\ne\n"
	deleteMarker = "\x00delete"
)

// scenario is a fixture clone: a task starts at baseSHA, other tasks land on main, then the task commits.
type scenario struct {
	repo    *testrepo.Repo
	baseSHA string
}

func newScenario(t *testing.T, files map[string]string) *scenario {
	t.Helper()
	r := testrepo.New(t)
	if len(files) > 0 {
		r.Commit("base content", writeAll(r, files)...)
	}
	return &scenario{repo: r, baseSHA: r.Run("rev-parse", "HEAD")}
}

func writeAll(r *testrepo.Repo, files map[string]string) []string {
	paths := make([]string, 0, len(files))
	for p, body := range files {
		r.Write(p, body)
		paths = append(paths, p)
	}
	return paths
}

// land commits files on main, as another task landing in the window.
func (s *scenario) land(msg string, files map[string]string) string {
	s.repo.Run("checkout", "-q", "main")
	return s.repo.Commit(msg, writeAll(s.repo, files)...)
}

func (s *scenario) landDelete(msg, path string) string {
	s.repo.Run("checkout", "-q", "main")
	s.repo.Run("rm", "-q", "--", path)
	s.repo.Run("commit", "-q", "-m", msg)
	return s.repo.Run("rev-parse", "HEAD")
}

// commitTask commits the task's change on top of the main tip and returns tip and head.
func (s *scenario) commitTask(files map[string]string) (tip, head string) {
	r := s.repo
	r.Run("checkout", "-q", "main")
	tip = r.Run("rev-parse", "HEAD")
	r.Run("checkout", "-q", "-B", "task", tip)
	for p, body := range files {
		if body == deleteMarker {
			r.Run("rm", "-q", "--", p)
			continue
		}
		r.Write(p, body)
	}
	r.Run("add", "-A")
	r.Run("commit", "-q", "-m", "task change")
	head = r.Run("rev-parse", "HEAD")
	r.Run("checkout", "-q", "main")
	return tip, head
}

func (s *scenario) run(t *testing.T, task registry.Task, cfg *config.Config, files map[string]string) []check.Finding {
	t.Helper()
	tip, head := s.commitTask(files)
	findings, err := guard.New(s.repo.Git).Run(context.Background(), check.Input{
		Config: cfg, Dir: s.repo.Dir, BaseSHA: s.baseSHA, BaseTip: tip, Head: head, Task: task,
	})
	require.NoError(t, err)
	return findings
}

func TestRevertGuard(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}

	t.Run("good core case: rewrite drops lines another task landed", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"F": baseFile})
		a := s.land("feat: A adds lines", map[string]string{"F": "a\nb\nA1\nA2\nc\nd\ne\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"F": baseFile})
		require.Len(t, got, 1)
		assert.Equal(t, guard.Name, got[0].Check)
		assert.Equal(t, "F", got[0].Path)
		assert.Equal(t, a, got[0].Commit)
		assert.Equal(t, 3, got[0].Line)
		assert.Contains(t, got[0].Detail, "2 line(s)")
		assert.Contains(t, got[0].Detail, "feat: A adds lines")
		assert.False(t, got[0].Waived)
		assert.Len(t, check.Blocking(got), 1)
	})
	t.Run("good control: appending next to window lines is no hit", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"F": baseFile})
		s.land("A", map[string]string{"F": "a\nb\nA1\nA2\nc\nd\ne\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"F": "a\nb\nA1\nmine\nA2\nc\nd\ne\nz\n"})
		assert.Empty(t, got)
	})
	t.Run("good control: deleting lines older than the window is no hit", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"F": baseFile})
		s.land("A", map[string]string{"F": "a\nb\nA1\nA2\nc\nd\ne\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"F": "a\nb\nA1\nA2\nc\ne\n"})
		assert.Empty(t, got)
	})
	t.Run("good control: lines the task added and removed itself are no hit", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"F": baseFile})
		s.land("A", map[string]string{"G": "other\n"})
		r := s.repo
		r.Run("checkout", "-q", "-B", "task", "main")
		r.Write("F", baseFile+"mine\n")
		r.Commit("task adds", "F")
		r.Write("F", baseFile)
		head := r.Commit("task removes", "F")
		got, err := guard.New(r.Git).Run(context.Background(), check.Input{
			Config: cfg, Dir: r.Dir, BaseSHA: s.baseSHA, BaseTip: r.Run("rev-parse", "main"), Head: head,
		})
		require.NoError(t, err)
		assert.Empty(t, got)
	})
	t.Run("bad whole-file reformat after another task changed two lines", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"F": "x1\nx2\nx3\nx4\nx5\nx6\n"})
		a := s.land("A edits two lines", map[string]string{"F": "x1\nX2\nx3\nX4\nx5\nx6\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"F": "Y1\nY2\nY3\nY4\nY5\nY6\n"})
		require.Len(t, got, 1)
		assert.Equal(t, a, got[0].Commit)
		assert.Equal(t, 2, got[0].Line)
		assert.Contains(t, got[0].Detail, "2 line(s)")
	})
	t.Run("bad deleting a file another task modified", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"G": "g1\ng2\n"})
		a := s.land("A appends to G", map[string]string{"G": "g1\ng2\ng3\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"G": deleteMarker})
		require.Len(t, got, 1)
		assert.Equal(t, a, got[0].Commit)
		assert.Equal(t, 3, got[0].Line)
		assert.Contains(t, got[0].Detail, "1 line(s)")
	})
	t.Run("bad two window commits give two findings in line order", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"F": baseFile})
		a1 := s.land("A1 first", map[string]string{"F": "a\nb\nONE\nc\nd\ne\n"})
		a2 := s.land("A2 second", map[string]string{"F": "TWO\na\nb\nONE\nc\nd\ne\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"F": baseFile})
		require.Len(t, got, 2)
		assert.Equal(t, a2, got[0].Commit)
		assert.Equal(t, 1, got[0].Line)
		assert.Equal(t, a1, got[1].Commit)
		assert.Equal(t, 4, got[1].Line)
	})
	t.Run("bad resurrected file", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"H": "h\n"})
		a := s.landDelete("A removes H", "H")
		got := s.run(t, registry.Task{}, cfg, map[string]string{"H": "h\n"})
		require.Len(t, got, 1)
		assert.Equal(t, "H", got[0].Path)
		assert.Equal(t, 0, got[0].Line)
		assert.Equal(t, a, got[0].Commit)
		assert.Contains(t, got[0].Detail, "A removes H")
	})
	t.Run("good control: a brand-new file is not resurrected", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"H": "h\n"})
		s.landDelete("A removes H", "H")
		got := s.run(t, registry.Task{}, cfg, map[string]string{"N": "new\n"})
		assert.Empty(t, got)
	})
	t.Run("good control: a file deleted before the window is not resurrected", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"H": "h\n"})
		s.landDelete("old removal", "H")
		s.baseSHA = s.repo.Run("rev-parse", "HEAD")
		s.land("A", map[string]string{"G": "g\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"H": "h\n"})
		assert.Empty(t, got)
	})
	t.Run("edge empty window runs no git", func(t *testing.T) {
		t.Parallel()
		calls := 0
		fake := runnerFunc(func(context.Context, string, ...string) (string, error) {
			calls++
			return "", errors.New("must not run")
		})
		got, err := guard.New(fake).Run(context.Background(), check.Input{BaseSHA: "abc", BaseTip: "abc", Head: "def"})
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.Zero(t, calls)
	})
	t.Run("edge generated path is skipped", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"gen/out.txt": baseFile})
		s.land("A", map[string]string{"gen/out.txt": "a\nb\nA1\nc\nd\ne\n"})
		withGen := &config.Config{Generated: []config.Generated{{Path: "gen"}}}
		got := s.run(t, registry.Task{}, withGen, map[string]string{"gen/out.txt": baseFile})
		assert.Empty(t, got)
		got = s.run(t, registry.Task{}, cfg, map[string]string{"gen/out.txt": baseFile})
		assert.Len(t, got, 1)
	})
	t.Run("edge nil config is accepted", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"F": baseFile})
		s.land("A", map[string]string{"F": "a\nb\nA1\nc\nd\ne\n"})
		got := s.run(t, registry.Task{}, nil, map[string]string{"F": baseFile})
		assert.Len(t, got, 1)
	})
	t.Run("edge path with space and non-ascii name", func(t *testing.T) {
		t.Parallel()
		const p = "dir one/mý fïle.txt"
		s := newScenario(t, map[string]string{p: baseFile})
		a := s.land("A", map[string]string{p: "a\nb\nA1\nc\nd\ne\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{p: baseFile})
		require.Len(t, got, 1)
		assert.Equal(t, p, got[0].Path)
		assert.Equal(t, a, got[0].Commit)
	})
	t.Run("edge resurrected path with space and non-ascii name", func(t *testing.T) {
		t.Parallel()
		const p = "sp ace/ünï.txt"
		s := newScenario(t, map[string]string{p: "x\n"})
		a := s.landDelete("A removes", p)
		got := s.run(t, registry.Task{}, cfg, map[string]string{p: "x\n"})
		require.Len(t, got, 1)
		assert.Equal(t, a, got[0].Commit)
	})
	t.Run("edge glob characters in a path are literal", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"x*.txt": "x\n", "xa.txt": "y\n"})
		s.landDelete("A removes xa", "xa.txt")
		got := s.run(t, registry.Task{}, cfg, map[string]string{"x*.txt": "x2\n", "N": "n\n"})
		assert.Empty(t, got)
	})
	t.Run("edge binary file the window left alone is skipped", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"b.bin": "a\x00b\x00c\n"})
		s.land("A edits another file", map[string]string{"G": "g\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"b.bin": "z\x00z\x00z\n"})
		assert.Empty(t, got)
	})
	t.Run("edge many hunks exceed one blame call", func(t *testing.T) {
		t.Parallel()
		const n = 900
		var base, landed, mine strings.Builder
		for i := range n {
			fmt.Fprintf(&base, "base%d\n", i)
			if i%2 == 0 {
				fmt.Fprintf(&landed, "landed%d\n", i)
				fmt.Fprintf(&mine, "mine%d\n", i)
				continue
			}
			fmt.Fprintf(&landed, "base%d\n", i)
			fmt.Fprintf(&mine, "base%d\n", i)
		}
		s := newScenario(t, map[string]string{"big": base.String()})
		a := s.land("A edits even lines", map[string]string{"big": landed.String()})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"big": mine.String()})
		require.Len(t, got, 1)
		assert.Equal(t, a, got[0].Commit)
		assert.Contains(t, got[0].Detail, fmt.Sprintf("%d line(s)", n/2))
	})
}

func TestRevertGuardWaivers(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	tests := []struct {
		supersede  func(sha string) registry.Supersede
		name       string
		wantWaived bool
	}{
		{name: "good prefix of seven", wantWaived: true, supersede: func(sha string) registry.Supersede {
			return registry.Supersede{Commit: sha[:7], Path: "F", Reason: "replaced by new design"}
		}},
		{name: "good full sha", wantWaived: true, supersede: func(sha string) registry.Supersede {
			return registry.Supersede{Commit: sha, Path: "F", Reason: "full"}
		}},
		{name: "bad prefix too short", supersede: func(sha string) registry.Supersede {
			return registry.Supersede{Commit: sha[:6], Path: "F", Reason: "short"}
		}},
		{name: "bad wrong path", supersede: func(sha string) registry.Supersede {
			return registry.Supersede{Commit: sha[:7], Path: "G", Reason: "path"}
		}},
		{name: "bad wrong commit", supersede: func(string) registry.Supersede {
			return registry.Supersede{Commit: "0000000", Path: "F", Reason: "commit"}
		}},
		{name: "edge empty commit", supersede: func(string) registry.Supersede {
			return registry.Supersede{Path: "F", Reason: "empty"}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newScenario(t, map[string]string{"F": baseFile})
			a := s.land("A", map[string]string{"F": "a\nb\nA1\nc\nd\ne\n"})
			task := registry.Task{Supersedes: []registry.Supersede{tt.supersede(a)}}
			got := s.run(t, task, cfg, map[string]string{"F": baseFile})
			require.Len(t, got, 1)
			assert.Equal(t, tt.wantWaived, got[0].Waived)
			if tt.wantWaived {
				assert.NotEmpty(t, got[0].Reason)
				assert.Empty(t, check.Blocking(got))
				return
			}
			assert.Empty(t, got[0].Reason)
			assert.Len(t, check.Blocking(got), 1)
		})
	}
	t.Run("good resurrected file can be waived", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"H": "h\n"})
		a := s.landDelete("A", "H")
		task := registry.Task{Supersedes: []registry.Supersede{{Commit: a[:8], Path: "H", Reason: "bring it back"}}}
		got := s.run(t, task, cfg, map[string]string{"H": "h\n"})
		require.Len(t, got, 1)
		assert.True(t, got[0].Waived)
		assert.Equal(t, "bring it back", got[0].Reason)
	})
}

func TestRevertGuardGitFailure(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	fake := runnerFunc(func(context.Context, string, ...string) (string, error) { return "", boom })
	_, err := guard.New(fake).Run(context.Background(), check.Input{BaseSHA: "a", BaseTip: "b", Head: "c"})
	require.ErrorIs(t, err, boom)
}

type runnerFunc func(ctx context.Context, dir string, args ...string) (string, error)

func (f runnerFunc) Run(ctx context.Context, dir string, args ...string) (string, error) {
	return f(ctx, dir, args...)
}

func TestRevertGuardRestores(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	const base = "a\nb\nlegacy()\nc\n"

	t.Run("good core case: the task keeps a line the window removed", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"F": base})
		a := s.land("refactor: A drops legacy", map[string]string{"F": "a\nb\nc\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"F": base})
		require.Len(t, got, 1)
		assert.Equal(t, "F", got[0].Path)
		assert.Equal(t, a, got[0].Commit)
		assert.Equal(t, 3, got[0].Line)
		assert.Contains(t, got[0].Detail, "re-adds 1 line(s)")
		assert.Contains(t, got[0].Detail, "refactor: A drops legacy")
		assert.Len(t, check.Blocking(got), 1)
	})
	t.Run("good control: a line that the tip still holds is no hit", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"F": "a\nreturn err\nb\nreturn err\n"})
		s.land("A", map[string]string{"F": "a\nreturn err\nb\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"F": "a\nreturn err\nb\nreturn err\n"})
		assert.Empty(t, got)
	})
	t.Run("good control: a line without a letter or digit is no hit", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"F": "a\n})\nb\n"})
		s.land("A", map[string]string{"F": "a\nb\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"F": "a\n})\nb\n"})
		assert.Empty(t, got)
	})
	t.Run("good control: a new line that the start did not hold is no hit", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"F": base})
		s.land("A", map[string]string{"F": "a\nb\nc\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"F": "a\nb\nc\nfresh()\n"})
		assert.Empty(t, got)
	})
	t.Run("edge waiver accepts the restore", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"F": base})
		a := s.land("A", map[string]string{"F": "a\nb\nc\n"})
		task := registry.Task{Supersedes: []registry.Supersede{{Commit: a[:12], Path: "F", Reason: "kept on purpose"}}}
		got := s.run(t, task, cfg, map[string]string{"F": base})
		require.Len(t, got, 1)
		assert.True(t, got[0].Waived)
		assert.Empty(t, check.Blocking(got))
	})
	t.Run("edge generated path is skipped", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"go.sum": base})
		s.land("A", map[string]string{"go.sum": "a\nb\nc\n"})
		gen := &config.Config{Generated: []config.Generated{{Path: "go.sum", Regenerate: "true"}}}
		got := s.run(t, registry.Task{}, gen, map[string]string{"go.sum": base})
		assert.Empty(t, got)
	})
}
