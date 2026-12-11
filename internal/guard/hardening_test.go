package guard_test

import (
	"context"
	"os"
	"path/filepath"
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
	twoLines     = "one\ntwo\n"
	landedLines  = "one\nLANDED\ntwo\n"
	binaryBase   = "a\x00b\x00c\n"
	binaryLanded = "a\x00B\x00c\n"
	binaryTask   = "z\x00z\x00z\n"
)

func runGuard(t *testing.T, r *testrepo.Repo, baseSHA, tip, head string, task registry.Task) []check.Finding {
	t.Helper()
	got, err := guard.New(r.Git).Run(context.Background(), check.Input{
		Config: &config.Config{}, Dir: r.Dir, BaseSHA: baseSHA, BaseTip: tip, Head: head, Task: task,
	})
	require.NoError(t, err)
	return got
}

func TestRevertGuardAttributes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		baseAttr string
		taskAttr string
	}{
		{name: "bad task adds -diff", taskAttr: "f.txt -diff\n"},
		{name: "bad task adds the binary macro", taskAttr: "f.txt binary\n"},
		{name: "bad task adds a glob -diff", taskAttr: "* -diff\n"},
		{name: "bad base already marks the file -diff", baseAttr: "f.txt -diff\n"},
		{name: "bad base already marks the file binary", baseAttr: "f.txt binary\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := testrepo.New(t)
			r.Write("f.txt", twoLines)
			paths := []string{"f.txt"}
			if tt.baseAttr != "" {
				r.Write(".gitattributes", tt.baseAttr)
				paths = append(paths, ".gitattributes")
			}
			baseSHA := r.Commit("base", paths...)
			r.Write("f.txt", landedLines)
			tip := r.Commit("A", "f.txt")
			r.Write("f.txt", twoLines)
			paths = []string{"f.txt"}
			if tt.taskAttr != "" {
				r.Write(".gitattributes", tt.taskAttr)
				paths = append(paths, ".gitattributes")
			}
			head := r.Commit("task reverts", paths...) // the worktree stays on the task head, as in the queue
			got := runGuard(t, r, baseSHA, tip, head, registry.Task{})
			require.Len(t, got, 1)
			assert.Equal(t, tip, got[0].Commit)
			assert.Equal(t, 2, got[0].Line)
			assert.Contains(t, got[0].Detail, "1 line(s)")
		})
	}
}

func TestRevertGuardBinaryFiles(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	t.Run("bad replacing a binary file a window commit changed", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"b.bin": binaryBase})
		a := s.land("A edits binary", map[string]string{"b.bin": binaryLanded})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"b.bin": binaryTask})
		require.Len(t, got, 1)
		assert.Equal(t, "b.bin", got[0].Path)
		assert.Equal(t, a, got[0].Commit)
		assert.Zero(t, got[0].Line)
		assert.Contains(t, got[0].Detail, "A edits binary")
		assert.False(t, got[0].Waived)
	})
	t.Run("bad deleting a binary file a window commit changed", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"b.bin": binaryBase})
		a := s.land("A edits binary", map[string]string{"b.bin": binaryLanded})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"b.bin": deleteMarker})
		require.Len(t, got, 1)
		assert.Equal(t, a, got[0].Commit)
		assert.Zero(t, got[0].Line)
	})
	t.Run("bad one finding per window commit that touched the path", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"b.bin": binaryBase})
		a1 := s.land("A1", map[string]string{"b.bin": binaryLanded})
		a2 := s.land("A2", map[string]string{"b.bin": "a\x00C\x00c\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"b.bin": binaryTask})
		require.Len(t, got, 2)
		assert.ElementsMatch(t, []string{a1, a2}, []string{got[0].Commit, got[1].Commit})
	})
	t.Run("good a window that left the binary file alone is no hit", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"b.bin": binaryBase})
		s.land("A edits another file", map[string]string{"G": "g\n"})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"b.bin": binaryTask})
		assert.Empty(t, got)
	})
	t.Run("good leaving the binary file untouched is no hit", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"b.bin": binaryBase})
		s.land("A edits binary", map[string]string{"b.bin": binaryLanded})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"N": "n\n"})
		assert.Empty(t, got)
	})
	t.Run("good the hit can be waived", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"b.bin": binaryBase})
		a := s.land("A edits binary", map[string]string{"b.bin": binaryLanded})
		task := registry.Task{Supersedes: []registry.Supersede{{Commit: a[:7], Path: "b.bin", Reason: "new asset"}}}
		got := s.run(t, task, cfg, map[string]string{"b.bin": binaryTask})
		require.Len(t, got, 1)
		assert.True(t, got[0].Waived)
		assert.Empty(t, check.Blocking(got))
	})
	t.Run("edge a text file turned binary by the task is judged as binary", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"f.txt": twoLines})
		a := s.land("A", map[string]string{"f.txt": landedLines})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"f.txt": "\x00\x00\n"})
		require.NotEmpty(t, got)
		assert.Equal(t, a, got[0].Commit)
	})
}

func TestRevertGuardIgnoreRevs(t *testing.T) {
	t.Parallel()
	const ignoreFile = ".git-blame-ignore-revs"
	tests := []struct {
		setup func(t *testing.T, r *testrepo.Repo) (baseSHA, tip, head string)
		name  string
	}{
		{name: "bad task lists the window commit", setup: func(t *testing.T, r *testrepo.Repo) (string, string, string) {
			r.Write("f.txt", "one\ntimeout = 10\nthree\n")
			r.Write(ignoreFile, "")
			baseSHA := r.Commit("base", "f.txt", ignoreFile)
			r.Write("f.txt", "one\ntimeout = 30\nthree\n")
			tip := r.Commit("other task: raise timeout", "f.txt")
			r.Write("f.txt", "one\ntimeout = 10\nthree\n")
			r.Write(ignoreFile, tip+"\n")
			return baseSHA, tip, r.Commit("task reverts", "f.txt", ignoreFile)
		}},
		{name: "bad a landed reformat lists an earlier window commit", setup: func(t *testing.T, r *testrepo.Repo) (string, string, string) {
			r.Write("f.txt", "one\ntimeout = 10\nthree\n")
			baseSHA := r.Commit("base", "f.txt")
			r.Write("f.txt", "one\ntimeout = 30\nthree\n")
			landed := r.Commit("other task: raise timeout", "f.txt")
			r.Write(ignoreFile, landed+"\n")
			tip := r.Commit("other task: reformat", ignoreFile)
			r.Write("f.txt", "one\ntimeout = 10\nthree\n")
			return baseSHA, tip, r.Commit("task reverts", "f.txt")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := testrepo.New(t)
			r.Run("config", "blame.ignoreRevsFile", ignoreFile)
			r.Run("config", "blame.markIgnoredLines", "true")
			r.Run("config", "blame.markUnblamableLines", "true")
			baseSHA, tip, head := tt.setup(t, r)
			got := runGuard(t, r, baseSHA, tip, head, registry.Task{})
			require.Len(t, got, 1)
			assert.Equal(t, 2, got[0].Line)
			assert.Contains(t, got[0].Detail, "1 line(s)")
		})
	}
}

// gitlinkRepo returns a repository with a gitlink at sub and the two commits it can point at.
func gitlinkRepo(t *testing.T) (r *testrepo.Repo, baseSHA, c1, c2 string) {
	t.Helper()
	r = testrepo.New(t)
	c1 = r.Run("rev-parse", "HEAD")
	r.Run("update-index", "--add", "--cacheinfo", "160000,"+c1+",sub")
	r.Run("commit", "-q", "-m", "add sub")
	baseSHA = r.Run("rev-parse", "HEAD")
	r.Write("x", "x\n")
	c2 = r.Commit("x", "x")
	return r, baseSHA, c1, c2
}

func TestRevertGuardGitlink(t *testing.T) {
	t.Parallel()
	t.Run("bad task reverts a gitlink bump", func(t *testing.T) {
		t.Parallel()
		r, baseSHA, c1, c2 := gitlinkRepo(t)
		r.Run("update-index", "--cacheinfo", "160000,"+c2+",sub")
		r.Run("commit", "-q", "-m", "window bumps sub")
		tip := r.Run("rev-parse", "HEAD")
		r.Run("update-index", "--cacheinfo", "160000,"+c1+",sub")
		r.Run("commit", "-q", "-m", "task reverts sub")
		got := runGuard(t, r, baseSHA, tip, r.Run("rev-parse", "HEAD"), registry.Task{})
		require.Len(t, got, 1)
		assert.Equal(t, "sub", got[0].Path)
		assert.Equal(t, tip, got[0].Commit)
		assert.Zero(t, got[0].Line)
	})
	t.Run("bad task removes a gitlink the window bumped", func(t *testing.T) {
		t.Parallel()
		r, baseSHA, _, c2 := gitlinkRepo(t)
		r.Run("update-index", "--cacheinfo", "160000,"+c2+",sub")
		r.Run("commit", "-q", "-m", "window bumps sub")
		tip := r.Run("rev-parse", "HEAD")
		r.Run("update-index", "--force-remove", "sub")
		r.Run("commit", "-q", "-m", "task removes sub")
		got := runGuard(t, r, baseSHA, tip, r.Run("rev-parse", "HEAD"), registry.Task{})
		require.Len(t, got, 1)
		assert.Equal(t, tip, got[0].Commit)
	})
	t.Run("bad task re-adds a gitlink a window commit removed", func(t *testing.T) {
		t.Parallel()
		r, baseSHA, c1, _ := gitlinkRepo(t)
		r.Run("update-index", "--force-remove", "sub")
		r.Run("commit", "-q", "-m", "window removes sub")
		tip := r.Run("rev-parse", "HEAD")
		r.Run("update-index", "--add", "--cacheinfo", "160000,"+c1+",sub")
		r.Run("commit", "-q", "-m", "task re-adds sub")
		got := runGuard(t, r, baseSHA, tip, r.Run("rev-parse", "HEAD"), registry.Task{})
		require.Len(t, got, 1)
		assert.Equal(t, tip, got[0].Commit)
	})
	t.Run("good a window that left the gitlink alone is no hit", func(t *testing.T) {
		t.Parallel()
		r, baseSHA, _, c2 := gitlinkRepo(t)
		tip := r.Run("rev-parse", "HEAD")
		r.Run("update-index", "--cacheinfo", "160000,"+c2+",sub")
		r.Run("commit", "-q", "-m", "task bumps sub")
		got := runGuard(t, r, baseSHA, tip, r.Run("rev-parse", "HEAD"), registry.Task{})
		assert.Empty(t, got)
	})
	t.Run("good the window bumped the gitlink but the task leaves it", func(t *testing.T) {
		t.Parallel()
		r, baseSHA, _, c2 := gitlinkRepo(t)
		r.Run("update-index", "--cacheinfo", "160000,"+c2+",sub")
		r.Run("commit", "-q", "-m", "window bumps sub")
		tip := r.Run("rev-parse", "HEAD")
		r.Write("y", "y\n")
		got := runGuard(t, r, baseSHA, tip, r.Commit("task adds y", "y"), registry.Task{})
		assert.Empty(t, got)
	})
}

func TestRevertGuardSymlink(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	require.NoError(t, os.Symlink("target-one", filepath.Join(r.Dir, "lnk")))
	baseSHA := r.Commit("base link", "lnk")
	require.NoError(t, os.Remove(filepath.Join(r.Dir, "lnk")))
	require.NoError(t, os.Symlink("target-two", filepath.Join(r.Dir, "lnk")))
	tip := r.Commit("window retargets link", "lnk")
	require.NoError(t, os.Remove(filepath.Join(r.Dir, "lnk")))
	require.NoError(t, os.Symlink("target-three", filepath.Join(r.Dir, "lnk")))
	head := r.Commit("task retargets link", "lnk")
	got := runGuard(t, r, baseSHA, tip, head, registry.Task{})
	require.Len(t, got, 1)
	assert.Equal(t, "lnk", got[0].Path)
	assert.Equal(t, tip, got[0].Commit)
	assert.Equal(t, 1, got[0].Line)
}

func TestRevertGuardMergeDeletion(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("H", "h\n")
	baseSHA := r.Commit("base", "H")
	r.Run("checkout", "-q", "-b", "side")
	r.Write("H", "h\nside\n")
	r.Commit("side edits H", "H")
	r.Run("checkout", "-q", "main")
	r.Write("G", "g\n")
	r.Commit("main adds G", "G")
	r.Run("merge", "-q", "--no-ff", "--no-commit", "side")
	r.Run("rm", "-q", "-f", "--", "H")
	r.Run("commit", "-q", "-m", "merge side and drop H")
	tip := r.Run("rev-parse", "HEAD")
	r.Write("H", "h\n")
	head := r.Commit("task re-adds H", "H")
	got := runGuard(t, r, baseSHA, tip, head, registry.Task{})
	require.Len(t, got, 1)
	assert.Equal(t, "H", got[0].Path)
	assert.Equal(t, tip, got[0].Commit)
	assert.Contains(t, got[0].Detail, "merge side and drop H")
}

func TestRevertGuardRenames(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	const (
		oldBody    = "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\n"
		landedBody = "l1\nl2\nl3\nWIN1\nWIN2\nl4\nl5\nl6\nl7\nl8\nl9\nl10\n"
	)
	setup := func(t *testing.T) (*scenario, string) {
		t.Helper()
		s := newScenario(t, map[string]string{"X": oldBody})
		return s, s.land("A adds lines to X", map[string]string{"X": landedBody})
	}
	t.Run("good pure rename of a file a window commit changed", func(t *testing.T) {
		t.Parallel()
		s, _ := setup(t)
		got := s.run(t, registry.Task{}, cfg, map[string]string{"X": deleteMarker, "Y": landedBody})
		assert.Empty(t, got)
	})
	t.Run("good rename with edits away from the window lines", func(t *testing.T) {
		t.Parallel()
		s, _ := setup(t)
		got := s.run(t, registry.Task{}, cfg, map[string]string{"X": deleteMarker,
			"Y": "l1\nL2\nl3\nWIN1\nWIN2\nl4\nl5\nl6\nl7\nl8\nl9\nl10\n"})
		assert.Empty(t, got)
	})
	t.Run("bad rename that drops the window lines is judged on the old path", func(t *testing.T) {
		t.Parallel()
		s, a := setup(t)
		got := s.run(t, registry.Task{}, cfg, map[string]string{"X": deleteMarker, "Y": oldBody})
		require.Len(t, got, 1)
		assert.Equal(t, "X", got[0].Path)
		assert.Equal(t, a, got[0].Commit)
		assert.Equal(t, 4, got[0].Line)
		assert.Contains(t, got[0].Detail, "2 line(s)")
	})
	t.Run("bad delete plus near-copy that drops the window lines still hits", func(t *testing.T) {
		t.Parallel()
		s, a := setup(t)
		got := s.run(t, registry.Task{}, cfg, map[string]string{"X": deleteMarker,
			"other/Z": "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\nextra\n"})
		require.Len(t, got, 1)
		assert.Equal(t, a, got[0].Commit)
	})
	t.Run("bad delete plus unrelated file still hits", func(t *testing.T) {
		t.Parallel()
		s, a := setup(t)
		got := s.run(t, registry.Task{}, cfg, map[string]string{"X": deleteMarker, "Z": "unrelated\n"})
		require.Len(t, got, 1)
		assert.Equal(t, a, got[0].Commit)
	})
	t.Run("bad rename onto a path a window commit deleted", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"X": oldBody, "Y": "gone\n"})
		a := s.landDelete("A removes Y", "Y")
		got := s.run(t, registry.Task{}, cfg, map[string]string{"X": deleteMarker, "Y": oldBody})
		require.Len(t, got, 1)
		assert.Equal(t, "Y", got[0].Path)
		assert.Equal(t, a, got[0].Commit)
	})
	t.Run("good rename with a path that has spaces", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t, map[string]string{"a dir/x file": oldBody})
		s.land("A", map[string]string{"a dir/x file": landedBody})
		got := s.run(t, registry.Task{}, cfg, map[string]string{"a dir/x file": deleteMarker, "b dir/ü y": landedBody})
		assert.Empty(t, got)
	})
}
