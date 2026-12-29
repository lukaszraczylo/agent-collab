package leftover_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/leftover"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const absGrepCmd = `grep -rn TODO "$(pwd -P)/src" || true`

// killedBase reports a base run that the context or a signal cut short as a plain result, not as an error.
type killedBase struct{ dir string }

func (k killedBase) Run(ctx context.Context, dir, command string) (cmdx.Result, error) {
	if dir == k.dir {
		return cmdx.Sh{}.Run(ctx, dir, command)
	}
	return cmdx.Result{Output: "truncated\n", Code: -1}, nil
}

func cacheDir(f *fixture) string {
	return filepath.Join(f.repo.Dir, ".git", "collab", "ratchet", "cache")
}

func TestRatchetKilledBaseIsNotCached(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]string{"list.txt": "a\n"})
	head := f.commit(map[string]string{"list.txt": "a\nb\n"})
	in := f.input(head, registry.Task{}, ratchetCfg(listCmd))
	_, err := leftover.Ratchet(f.repo.Git, killedBase{dir: f.repo.Dir}).Run(context.Background(), in)
	require.Error(t, err)
	entries, readErr := os.ReadDir(cacheDir(f))
	if readErr == nil {
		assert.Empty(t, entries, "an interrupted base run must not leave a cache entry")
	}
	assertNoLeftovers(t, f)
}

func TestRatchetAbsolutePaths(t *testing.T) {
	t.Parallel()
	t.Run("good unchanged lines with absolute paths are no findings", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, map[string]string{"src/a.txt": "TODO one\n"})
		head := f.commit(map[string]string{"other.txt": "x\n"})
		got := run(t, leftover.Ratchet(f.repo.Git, cmdx.Sh{}), f.input(head, registry.Task{}, ratchetCfg(absGrepCmd)))
		assert.Empty(t, got)
		assertNoLeftovers(t, f)
	})
	t.Run("bad a new line with an absolute path is one finding", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, map[string]string{"src/a.txt": "TODO one\n"})
		head := f.commit(map[string]string{"src/a.txt": "TODO one\nTODO two\n"})
		got := run(t, leftover.Ratchet(f.repo.Git, cmdx.Sh{}), f.input(head, registry.Task{}, ratchetCfg(absGrepCmd)))
		require.Len(t, got, 1)
		assert.Contains(t, got[0].Detail, "src/a.txt:2:TODO two")
		assert.NotContains(t, got[0].Detail, f.repo.Dir)
		assertNoLeftovers(t, f)
	})
	t.Run("good the cache holds normalised output", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, map[string]string{"src/a.txt": "TODO one\n"})
		head := f.commit(map[string]string{"other.txt": "x\n"})
		in := f.input(head, registry.Task{}, ratchetCfg(absGrepCmd))
		run(t, leftover.Ratchet(f.repo.Git, cmdx.Sh{}), in)
		entries, err := os.ReadDir(cacheDir(f))
		require.NoError(t, err)
		require.Len(t, entries, 1)
		data, err := os.ReadFile(filepath.Join(cacheDir(f), entries[0].Name()))
		require.NoError(t, err)
		assert.NotContains(t, string(data), "wt-")
		assert.Contains(t, string(data), "src/a.txt:1:TODO one")
	})
	t.Run("edge a symlinked checkout path still normalises", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, map[string]string{"src/a.txt": "TODO one\n"})
		head := f.commit(map[string]string{"other.txt": "x\n"})
		link := filepath.Join(t.TempDir(), "link")
		require.NoError(t, os.Symlink(f.repo.Dir, link))
		in := f.input(head, registry.Task{}, ratchetCfg(absGrepCmd))
		in.Dir = link
		got := run(t, leftover.Ratchet(f.repo.Git, cmdx.Sh{}), in)
		assert.Empty(t, got)
	})
	t.Run("edge a symlinked git dir still normalises", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, map[string]string{"src/a.txt": "TODO one\n"})
		head := f.commit(map[string]string{"other.txt": "x\n"})
		link := filepath.Join(t.TempDir(), "gitlink")
		require.NoError(t, os.Symlink(filepath.Join(f.repo.Dir, ".git"), link))
		in := f.input(head, registry.Task{}, ratchetCfg(`grep -rn TODO "$PWD/src" || true`))
		in.CommonDir = link
		got := run(t, leftover.Ratchet(f.repo.Git, cmdx.Sh{}), in)
		assert.Empty(t, got)
	})
}

func TestRatchetPrunesOldCache(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]string{"list.txt": "a\n"})
	head := f.commit(map[string]string{"list.txt": "a\nb\n"})
	cache := cacheDir(f)
	require.NoError(t, os.MkdirAll(cache, 0o700))
	age := func(name string, d time.Duration) string {
		path := filepath.Join(cache, name)
		require.NoError(t, os.WriteFile(path, []byte("x\n"), 0o600))
		when := time.Now().Add(-d)
		require.NoError(t, os.Chtimes(path, when, when))
		return path
	}
	oldOther := age(strings.Repeat("1", 40)+".aaaa", 8*24*time.Hour)
	freshOther := age(strings.Repeat("2", 40)+".bbbb", 6*24*time.Hour)
	oldSameTip := age(f.tip+".cccc", 30*24*time.Hour)
	oldTmp := age("tmp-12345", 8*24*time.Hour)

	run(t, leftover.Ratchet(f.repo.Git, cmdx.Sh{}), f.input(head, registry.Task{}, ratchetCfg(listCmd)))

	assert.NoFileExists(t, oldOther, "an old entry of another base tip is pruned")
	assert.NoFileExists(t, oldTmp, "an old temp file of a crashed write is pruned")
	assert.FileExists(t, freshOther, "a recent entry of another base tip stays")
	assert.FileExists(t, oldSameTip, "entries of the current base tip stay whatever their age")
}

func TestRatchetWriteErrorIsReported(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]string{"list.txt": "a\n"})
	head := f.commit(map[string]string{"list.txt": "a\nb\n"})
	require.NoError(t, os.MkdirAll(filepath.Dir(cacheDir(f)), 0o700))
	require.NoError(t, os.WriteFile(cacheDir(f), []byte("not a directory"), 0o600))
	_, err := leftover.Ratchet(f.repo.Git, cmdx.Sh{}).Run(context.Background(), f.input(head, registry.Task{}, ratchetCfg(listCmd)))
	require.ErrorContains(t, err, "cache")
	assertNoLeftovers(t, f)
}
