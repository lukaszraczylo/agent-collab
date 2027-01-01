package radar_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/radar"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

const fiveLines = "1\n2\n3\n4\n5\n"

// branchOff commits files on a new branch agent/<id> forked from the current main, and returns to main.
func branchOff(r *testrepo.Repo, id string, files map[string]string) {
	r.Run("checkout", "-q", "-B", "agent/"+id, "main")
	for p, body := range files {
		r.Write(p, body)
	}
	r.Run("add", "-A")
	r.Run("commit", "-q", "-m", id)
	r.Run("checkout", "-q", "main")
}

func onMain(r *testrepo.Repo, msg string, files map[string]string) {
	r.Run("checkout", "-q", "main")
	for p, body := range files {
		r.Write(p, body)
	}
	r.Run("add", "-A")
	r.Run("commit", "-q", "-m", msg)
}

func newRepo(t *testing.T, files map[string]string) *testrepo.Repo {
	t.Helper()
	r := testrepo.New(t)
	if len(files) == 0 {
		return r
	}
	for p, body := range files {
		r.Write(p, body)
	}
	r.Run("add", "-A")
	r.Run("commit", "-q", "-m", "base")
	return r
}

func task(id string, state registry.State, scope ...string) registry.Task {
	return registry.Task{ID: id, Branch: registry.BranchFor(id), State: state, Scope: scope}
}

func scan(t *testing.T, r *testrepo.Repo, tasks ...registry.Task) radar.Report {
	t.Helper()
	rep, err := radar.Scan(context.Background(), r.Git, r.Dir, "main", tasks)
	require.NoError(t, err)
	return rep
}

func TestScanPairs(t *testing.T) {
	t.Parallel()
	t.Run("bad two branches changing the same line are a pair", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t, map[string]string{"f.txt": fiveLines})
		branchOff(r, "a", map[string]string{"f.txt": "1\nA\n3\n4\n5\n"})
		branchOff(r, "b", map[string]string{"f.txt": "1\nB\n3\n4\n5\n"})
		rep := scan(t, r, task("b", registry.StateActive), task("a", registry.StateQueued))
		assert.Equal(t, []radar.Pair{{A: "a", B: "b", Files: []string{"f.txt"}}}, rep.Pairs)
		assert.Empty(t, rep.Lags)
	})
	t.Run("good disjoint branches are no pair", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t, map[string]string{"f.txt": fiveLines, "g.txt": fiveLines})
		branchOff(r, "a", map[string]string{"f.txt": "1\nA\n3\n4\n5\n"})
		branchOff(r, "b", map[string]string{"g.txt": "1\nB\n3\n4\n5\n"})
		assert.Empty(t, scan(t, r, task("a", registry.StateActive), task("b", registry.StateActive)).Pairs)
	})
	t.Run("good different regions of one file merge cleanly", func(t *testing.T) {
		t.Parallel()
		lines := "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n"
		r := newRepo(t, map[string]string{"f.txt": lines})
		branchOff(r, "a", map[string]string{"f.txt": "A\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n"})
		branchOff(r, "b", map[string]string{"f.txt": "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\nB\n"})
		assert.Empty(t, scan(t, r, task("a", registry.StateActive), task("b", registry.StateActive)).Pairs)
	})
	t.Run("bad a branch that conflicts with the base names the base", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t, map[string]string{"f.txt": fiveLines})
		branchOff(r, "a", map[string]string{"f.txt": "1\nA\n3\n4\n5\n"})
		onMain(r, "main edit", map[string]string{"f.txt": "1\nM\n3\n4\n5\n"})
		rep := scan(t, r, task("a", registry.StateActive))
		assert.Equal(t, []radar.Pair{{A: "a", B: "main", Files: []string{"f.txt"}}}, rep.Pairs)
	})
	t.Run("good order is by id: base pair first, then later tasks", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t, map[string]string{"f.txt": fiveLines})
		branchOff(r, "a", map[string]string{"f.txt": "1\nA\n3\n4\n5\n"})
		branchOff(r, "b", map[string]string{"f.txt": "1\nB\n3\n4\n5\n"})
		branchOff(r, "c", map[string]string{"f.txt": "1\nC\n3\n4\n5\n"})
		onMain(r, "main edit", map[string]string{"f.txt": "1\nM\n3\n4\n5\n"})
		rep := scan(t, r, task("c", registry.StateActive), task("a", registry.StateActive), task("b", registry.StateActive))
		want := []radar.Pair{
			{A: "a", B: "main", Files: []string{"f.txt"}},
			{A: "a", B: "b", Files: []string{"f.txt"}},
			{A: "a", B: "c", Files: []string{"f.txt"}},
			{A: "b", B: "main", Files: []string{"f.txt"}},
			{A: "b", B: "c", Files: []string{"f.txt"}},
			{A: "c", B: "main", Files: []string{"f.txt"}},
		}
		assert.Equal(t, want, rep.Pairs)
	})
	t.Run("bad several conflicting files are sorted, with space and non-ascii names", func(t *testing.T) {
		t.Parallel()
		base := map[string]string{"z.txt": fiveLines, "my dir/ü f.txt": fiveLines, "a.txt": fiveLines}
		r := newRepo(t, base)
		edit := func(s string) map[string]string {
			return map[string]string{"z.txt": s, "my dir/ü f.txt": s, "a.txt": s}
		}
		branchOff(r, "a", edit("A\n"))
		branchOff(r, "b", edit("B\n"))
		rep := scan(t, r, task("a", registry.StateActive), task("b", registry.StateActive))
		require.Len(t, rep.Pairs, 1)
		assert.Equal(t, []string{"a.txt", "my dir/ü f.txt", "z.txt"}, rep.Pairs[0].Files)
	})
	t.Run("bad modify and delete conflict is listed", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t, map[string]string{"f.txt": fiveLines})
		branchOff(r, "a", map[string]string{"f.txt": "1\nA\n3\n4\n5\n"})
		r.Run("checkout", "-q", "-B", "agent/b", "main")
		r.Run("rm", "-q", "f.txt")
		r.Run("commit", "-q", "-m", "b deletes")
		r.Run("checkout", "-q", "main")
		rep := scan(t, r, task("a", registry.StateActive), task("b", registry.StateActive))
		assert.Equal(t, []radar.Pair{{A: "a", B: "b", Files: []string{"f.txt"}}}, rep.Pairs)
	})
	t.Run("bad add and add conflict is listed", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t, nil)
		branchOff(r, "a", map[string]string{"n.txt": "a\n"})
		branchOff(r, "b", map[string]string{"n.txt": "b\n"})
		rep := scan(t, r, task("a", registry.StateActive), task("b", registry.StateActive))
		assert.Equal(t, []radar.Pair{{A: "a", B: "b", Files: []string{"n.txt"}}}, rep.Pairs)
	})
}

func TestScanSkips(t *testing.T) {
	t.Parallel()
	r := newRepo(t, map[string]string{"f.txt": fiveLines})
	branchOff(r, "a", map[string]string{"f.txt": "1\nA\n3\n4\n5\n"})
	branchOff(r, "b", map[string]string{"f.txt": "1\nB\n3\n4\n5\n"})
	t.Run("good non-live states are skipped", func(t *testing.T) {
		t.Parallel()
		for _, st := range []registry.State{registry.StateLanded, registry.StateAbandoned, registry.StateRejected} {
			rep := scan(t, r, task("a", registry.StateActive), task("b", st))
			if st == registry.StateRejected {
				assert.Len(t, rep.Pairs, 1, "rejected tasks still hold their scope, so they are scanned")
				continue
			}
			assert.Empty(t, rep.Pairs, string(st))
		}
	})
	t.Run("good missing branch is skipped, not an error", func(t *testing.T) {
		t.Parallel()
		rep := scan(t, r, task("a", registry.StateActive), task("ghost", registry.StateActive))
		assert.Empty(t, rep.Pairs)
	})
	t.Run("good empty branch field falls back to agent/<id>", func(t *testing.T) {
		t.Parallel()
		blank := registry.Task{ID: "b", State: registry.StateActive}
		rep := scan(t, r, task("a", registry.StateActive), blank)
		assert.Len(t, rep.Pairs, 1)
	})
	t.Run("edge no tasks", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, radar.Report{}, scan(t, r))
	})
	t.Run("bad unknown base is an error", func(t *testing.T) {
		t.Parallel()
		_, err := radar.Scan(context.Background(), r.Git, r.Dir, "nope", []registry.Task{task("a", registry.StateActive)})
		require.Error(t, err)
	})
	t.Run("bad base that looks like an option is an error", func(t *testing.T) {
		t.Parallel()
		_, err := radar.Scan(context.Background(), r.Git, r.Dir, "--stdin", nil)
		require.Error(t, err)
	})
}

func TestScanLags(t *testing.T) {
	t.Parallel()
	r := newRepo(t, map[string]string{"src/a.txt": "a\n", "docs/d.txt": "d\n"})
	branchOff(r, "a", map[string]string{"src/new.txt": "n\n"})
	branchOff(r, "wide", map[string]string{"w.txt": "w\n"})
	branchOff(r, "none", map[string]string{"n.txt": "n\n"})
	onMain(r, "src one", map[string]string{"src/a.txt": "a1\n"})
	onMain(r, "docs one", map[string]string{"docs/d.txt": "d1\n"})
	onMain(r, "src two", map[string]string{"src/b.txt": "b\n"})
	branchOff(r, "fresh", map[string]string{"f.txt": "f\n"})

	rep := scan(t, r,
		task("a", registry.StateActive, "src"),
		task("fresh", registry.StateActive, "src"),
		task("wide", registry.StateActive, "."),
		task("none", registry.StateActive),
	)
	assert.Empty(t, rep.Pairs)
	assert.Equal(t, []radar.Lag{
		{Task: "a", Behind: 3, Touching: 2},
		{Task: "none", Behind: 3, Touching: 0},
		{Task: "wide", Behind: 3, Touching: 3},
	}, rep.Lags, "a task level with the base has no lag entry")
}

func TestScanTouchesNothing(t *testing.T) {
	t.Parallel()
	r := newRepo(t, map[string]string{"f.txt": fiveLines})
	branchOff(r, "a", map[string]string{"f.txt": "1\nA\n3\n4\n5\n"})
	branchOff(r, "b", map[string]string{"f.txt": "1\nB\n3\n4\n5\n"})
	onMain(r, "main edit", map[string]string{"f.txt": "1\nM\n3\n4\n5\n"})
	r.Write("untracked.txt", "left alone\n")
	r.Write("f.txt", "1\n2\ndirty\n4\n5\n")

	indexPath := filepath.Join(r.Dir, ".git", "index")
	indexBefore := readFile(t, indexPath)
	statusBefore := r.Run("status", "--porcelain")
	worktreesBefore := r.Run("worktree", "list")
	headBefore := r.Run("rev-parse", "HEAD")
	require.NotEmpty(t, statusBefore, "the fixture must start dirty to prove the scan leaves it alone")

	rep := scan(t, r, task("a", registry.StateActive), task("b", registry.StateActive))
	require.Len(t, rep.Pairs, 3)

	indexAfter := readFile(t, indexPath)
	assert.Equal(t, indexBefore, indexAfter)
	assert.Equal(t, statusBefore, r.Run("status", "--porcelain"))
	assert.Equal(t, worktreesBefore, r.Run("worktree", "list"))
	assert.Equal(t, headBefore, r.Run("rev-parse", "HEAD"))
	assert.Equal(t, "1\n2\ndirty\n4\n5\n", string(readFile(t, filepath.Join(r.Dir, "f.txt"))))
}

func TestScanCleanFixtureStatus(t *testing.T) {
	t.Parallel()
	r := newRepo(t, map[string]string{"f.txt": fiveLines})
	branchOff(r, "a", map[string]string{"f.txt": "1\nA\n3\n4\n5\n"})
	branchOff(r, "b", map[string]string{"f.txt": "1\nB\n3\n4\n5\n"})
	require.Empty(t, r.Run("status", "--porcelain"))
	scan(t, r, task("a", registry.StateActive), task("b", registry.StateActive))
	assert.Empty(t, r.Run("status", "--porcelain"))
	assert.Empty(t, r.Run("diff", "--cached", "--name-only"))
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	// #nosec G304 -- path is built from the fixture's temp dir.
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return data
}

func TestScanRef(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*testrepo.Repo, string) {
		t.Helper()
		r := newRepo(t, map[string]string{"f.txt": fiveLines, "g.txt": fiveLines})
		branchOff(r, "a", map[string]string{"f.txt": "1\nA\n3\n4\n5\n"})
		r.Run("checkout", "-q", "-b", "outside", "main")
		return r, r.Run("rev-parse", "HEAD")
	}
	commitOutside := func(r *testrepo.Repo, files map[string]string) string {
		for p, body := range files {
			r.Write(p, body)
		}
		r.Run("add", "-A")
		r.Run("commit", "-q", "-m", "outside")
		sha := r.Run("rev-parse", "HEAD")
		r.Run("checkout", "-q", "main")
		return sha
	}
	tests := []struct {
		name  string
		files map[string]string
		want  []radar.Pair
	}{
		{name: "good disjoint change is no pair", files: map[string]string{"g.txt": "1\nX\n3\n4\n5\n"}},
		{
			name: "bad change that conflicts with a live task names it", files: map[string]string{"f.txt": "1\nX\n3\n4\n5\n"},
			want: []radar.Pair{{A: "origin/x", B: "a", Files: []string{"f.txt"}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, _ := setup(t)
			sha := commitOutside(r, tt.files)
			pairs, err := radar.ScanRef(context.Background(), r.Git, r.Dir, "origin/x", sha, "main", []registry.Task{task("a", registry.StateActive)})
			require.NoError(t, err)
			assert.Equal(t, tt.want, pairs)
		})
	}
	t.Run("bad option-like ref is refused", func(t *testing.T) {
		t.Parallel()
		r, _ := setup(t)
		_, err := radar.ScanRef(context.Background(), r.Git, r.Dir, "x", "--output=y", "main", nil)
		require.Error(t, err)
	})
}

// countingGit counts the merge-tree processes of a scan.
type countingGit struct {
	gitx.InputRunner
	merges *int
}

func (c countingGit) Run(ctx context.Context, dir string, args ...string) (string, error) {
	if args[0] == "merge-tree" {
		*c.merges++
	}
	return c.InputRunner.Run(ctx, dir, args...)
}

func (c countingGit) RunInput(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	*c.merges++
	return c.InputRunner.RunInput(ctx, dir, stdin, args...)
}

// oneByOne hides RunInput, so a scan merges one pair per process.
type oneByOne struct{ gitx.Runner }

func counting(t *testing.T, r *testrepo.Repo) (countingGit, *int) {
	t.Helper()
	in, ok := r.Git.(gitx.InputRunner)
	require.True(t, ok)
	n := new(int)
	return countingGit{InputRunner: in, merges: n}, n
}

func TestScanBatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	setup := func(t *testing.T) (*testrepo.Repo, []registry.Task) {
		t.Helper()
		r := newRepo(t, map[string]string{"f.txt": fiveLines, "z.txt": fiveLines})
		branchOff(r, "a", map[string]string{"z.txt": "A\n", "f.txt": "A\n"})
		branchOff(r, "b", map[string]string{"g.txt": "b\n"})
		branchOff(r, "c", map[string]string{"z.txt": "C\n", "f.txt": "C\n"})
		onMain(r, "main edit", map[string]string{"f.txt": "M\n"})
		return r, []registry.Task{task("a", registry.StateActive), task("b", registry.StateActive), task("c", registry.StateActive)}
	}
	orphan := func(r *testrepo.Repo, id string) {
		r.Run("checkout", "-q", "--orphan", "agent/"+id)
		r.Run("commit", "-q", "-m", "orphan")
		r.Run("checkout", "-q", "main")
	}

	t.Run("good one process gives the report of one process per pair", func(t *testing.T) {
		t.Parallel()
		r, tasks := setup(t)
		git, n := counting(t, r)
		got, err := radar.Scan(ctx, git, r.Dir, "main", tasks)
		require.NoError(t, err)
		assert.Equal(t, 1, *n)
		want, err := radar.Scan(ctx, oneByOne{r.Git}, r.Dir, "main", tasks)
		require.NoError(t, err)
		require.NotEmpty(t, want.Pairs)
		assert.Equal(t, want, got)
	})
	t.Run("bad one unmergeable pair gives the error of one process per pair", func(t *testing.T) {
		t.Parallel()
		r, tasks := setup(t)
		orphan(r, "bb")
		tasks = append(tasks, task("bb", registry.StateActive))
		git, n := counting(t, r)
		_, got := radar.Scan(ctx, git, r.Dir, "main", tasks)
		_, want := radar.Scan(ctx, oneByOne{r.Git}, r.Dir, "main", tasks)
		require.Error(t, want)
		require.EqualError(t, got, want.Error())
		assert.Greater(t, *n, 1, "the batch must fail and fall back")

		_, got = radar.ScanRef(ctx, git, r.Dir, "x", "refs/heads/agent/a", "main", tasks)
		_, want = radar.ScanRef(ctx, oneByOne{r.Git}, r.Dir, "x", "refs/heads/agent/a", "main", tasks)
		require.Error(t, want)
		require.EqualError(t, got, want.Error())
	})
	t.Run("edge a base with a space is merged one by one", func(t *testing.T) {
		t.Parallel()
		r, tasks := setup(t)
		got, err := radar.ScanRef(ctx, r.Git, r.Dir, "x", "refs/heads/agent/a", ":/main edit", tasks)
		require.NoError(t, err)
		require.NotEmpty(t, got)
		assert.Equal(t, radar.Pair{A: "x", B: ":/main edit", Files: []string{"f.txt"}}, got[0])
	})
	t.Run("bad a branch that points to a missing object gives the show-ref error", func(t *testing.T) {
		t.Parallel()
		r, tasks := setup(t)
		r.Write(".git/refs/heads/agent/d", "1234567890123456789012345678901234567890\n")
		_, err := radar.Scan(ctx, r.Git, r.Dir, "main", append(tasks, task("d", registry.StateActive)))
		require.ErrorContains(t, err, "radar: check refs/heads/agent/d: git show-ref")
	})
	t.Run("edge a ref below the branch name is not the branch", func(t *testing.T) {
		t.Parallel()
		r, tasks := setup(t)
		r.Run("branch", "agent/d/sub", "agent/a")
		got, err := radar.Scan(ctx, r.Git, r.Dir, "main", append(tasks, task("d", registry.StateActive)))
		require.NoError(t, err)
		want, err := radar.Scan(ctx, r.Git, r.Dir, "main", tasks)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})
}
