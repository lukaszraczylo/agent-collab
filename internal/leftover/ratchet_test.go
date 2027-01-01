package leftover_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/leftover"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

const (
	todoCmd = "grep -rn TODO src || true"
	listCmd = "cat list.txt"
)

// countingSh runs commands for real and records where they ran.
type countingSh struct {
	failDir string
	dirs    []string
	mu      sync.Mutex
}

func (c *countingSh) Run(ctx context.Context, dir, command string) (cmdx.Result, error) {
	c.mu.Lock()
	c.dirs = append(c.dirs, dir)
	c.mu.Unlock()
	if c.failDir != "" && dir != c.failDir {
		return cmdx.Result{}, errors.New("boom")
	}
	return cmdx.Sh{}.Run(ctx, dir, command)
}

func (c *countingSh) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.dirs)
}

func ratchetCfg(cmds ...string) *config.Config { return &config.Config{Ratchet: cmds} }

func details(fs []check.Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Detail)
	}
	return out
}

func assertNoLeftovers(t *testing.T, f *fixture) {
	t.Helper()
	assert.Equal(t, 1, strings.Count(f.repo.Run("worktree", "list"), "\n")+1, "only the main worktree must remain")
	entries, err := filepath.Glob(filepath.Join(queue.LandRoot(filepath.Join(f.repo.Dir, ".git")), "_ratchet-*"))
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestRatchetLines(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		base   map[string]string
		change map[string]string
		cmd    string
		want   []string
	}{
		{name: "bad new line is a finding",
			base:   map[string]string{"src/a.txt": "TODO one\nTODO two\n"},
			change: map[string]string{"src/a.txt": "TODO one\nTODO two\nTODO three\n"},
			cmd:    todoCmd, want: []string{"src/a.txt:3:TODO three"}},
		{name: "good unchanged lines are not findings",
			base:   map[string]string{"src/a.txt": "TODO one\n"},
			change: map[string]string{"src/b.txt": "plain\n"},
			cmd:    todoCmd},
		{name: "good removed line is not a finding",
			base:   map[string]string{"src/a.txt": "TODO one\nTODO two\n"},
			change: map[string]string{"src/a.txt": "TODO one\n"},
			cmd:    todoCmd},
		{name: "bad duplicate beyond the base count is a finding once",
			base:   map[string]string{"list.txt": "x\nx\ny\n"},
			change: map[string]string{"list.txt": "x\nx\nx\nx\ny\n"},
			cmd:    listCmd, want: []string{"x"}},
		{name: "good fewer duplicates than base",
			base:   map[string]string{"list.txt": "x\nx\ny\n"},
			change: map[string]string{"list.txt": "x\ny\n"},
			cmd:    listCmd},
		{name: "good reordered lines are the same multiset",
			base:   map[string]string{"list.txt": "a\nb\nc\n"},
			change: map[string]string{"list.txt": "c\nb\na\n"},
			cmd:    listCmd},
		{name: "edge whitespace and blank lines are trimmed",
			base:   map[string]string{"list.txt": "a\n\n  b  \n"},
			change: map[string]string{"list.txt": "  a\nb\r\n\n\n"},
			cmd:    listCmd},
		{name: "edge non-zero exit is not an error",
			base:   map[string]string{"list.txt": "a\n"},
			change: map[string]string{"list.txt": "a\nnew\n"},
			cmd:    "cat list.txt; exit 3", want: []string{"new"}},
		{name: "edge no output on either side",
			base:   map[string]string{"list.txt": ""},
			change: map[string]string{"other.txt": "x\n"},
			cmd:    "true"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, tt.base)
			head := f.commit(tt.change)
			got := run(t, leftover.Ratchet(f.repo.Git, cmdx.Sh{}), f.input(head, registry.Task{}, ratchetCfg(tt.cmd)))
			assert.Equal(t, tt.want, nilIfEmpty(details(got)))
			for _, g := range got {
				assert.Equal(t, leftover.RatchetName, g.Check)
				assert.Equal(t, tt.cmd, g.Path)
			}
			assertNoLeftovers(t, f)
		})
	}
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

func TestRatchetCache(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]string{"list.txt": "a\n"})
	head := f.commit(map[string]string{"list.txt": "a\nb\n"})
	sh := &countingSh{}
	c := leftover.Ratchet(f.repo.Git, sh)
	in := f.input(head, registry.Task{}, ratchetCfg(listCmd))

	first := run(t, c, in)
	assert.Equal(t, []string{"b"}, details(first))
	assert.Equal(t, 2, sh.calls(), "first run executes the command on head and on the base tip")

	second := run(t, c, in)
	assert.Equal(t, details(first), details(second))
	assert.Equal(t, 3, sh.calls(), "second run on the same base tip executes the command on head only")

	cache := filepath.Join(f.repo.Dir, ".git", "collab", "ratchet", "cache")
	files, err := os.ReadDir(cache)
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.True(t, strings.HasPrefix(files[0].Name(), f.tip+"."))
	info, err := os.Stat(filepath.Join(cache, files[0].Name()))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	dirInfo, err := os.Stat(cache)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

	t.Run("cached output decides the result", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(cache, files[0].Name()), []byte("a\nb\n"), 0o600))
		assert.Empty(t, run(t, c, in))
	})
	t.Run("a different command has its own cache entry", func(t *testing.T) {
		other := f.input(head, registry.Task{}, ratchetCfg(listCmd, "cat list.txt | sort"))
		got := run(t, c, other)
		assert.Equal(t, []string{"b"}, details(got), "the first command stays cached with the edited base, the second runs fresh")
		entries, err := os.ReadDir(cache)
		require.NoError(t, err)
		assert.Len(t, entries, 2)
	})
	assertNoLeftovers(t, f)
}

func TestRatchetEdges(t *testing.T) {
	t.Parallel()
	t.Run("good no commands runs nothing", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, nil)
		head := f.commit(map[string]string{"a": "x\n"})
		sh := &countingSh{}
		got := run(t, leftover.Ratchet(f.repo.Git, sh), f.input(head, registry.Task{}, &config.Config{}))
		assert.Empty(t, got)
		assert.Zero(t, sh.calls())
	})
	t.Run("bad base command failure is an error and the worktree is removed", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, map[string]string{"list.txt": "a\n"})
		head := f.commit(map[string]string{"list.txt": "a\nb\n"})
		sh := &countingSh{failDir: f.repo.Dir}
		in := f.input(head, registry.Task{}, ratchetCfg(listCmd))
		_, err := leftover.Ratchet(f.repo.Git, sh).Run(context.Background(), in)
		require.ErrorContains(t, err, "boom")
		assertNoLeftovers(t, f)
		_, statErr := os.Stat(filepath.Join(f.repo.Dir, ".git", "collab", "ratchet", "cache"))
		assert.True(t, os.IsNotExist(statErr), "a failed base run must not leave a cache entry")
	})
	t.Run("bad base tip that is not a commit id", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, nil)
		head := f.commit(map[string]string{"a": "x\n"})
		in := f.input(head, registry.Task{}, ratchetCfg("true"))
		in.BaseTip = "../../escape"
		_, err := leftover.Ratchet(f.repo.Git, cmdx.Sh{}).Run(context.Background(), in)
		require.ErrorContains(t, err, "not a commit id")
	})
	t.Run("bad unknown base tip fails and cleans up", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, nil)
		head := f.commit(map[string]string{"a": "x\n"})
		in := f.input(head, registry.Task{}, ratchetCfg("true"))
		in.BaseTip = strings.Repeat("0", 40)
		_, err := leftover.Ratchet(f.repo.Git, cmdx.Sh{}).Run(context.Background(), in)
		require.Error(t, err)
		assertNoLeftovers(t, f)
	})
	t.Run("edge cancelled context still removes the worktree", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, map[string]string{"list.txt": "a\n"})
		head := f.commit(map[string]string{"list.txt": "a\nb\n"})
		ctx, cancel := context.WithCancel(context.Background())
		sh := cancelAfterBase{cancel: cancel, dir: f.repo.Dir}
		_, err := leftover.Ratchet(f.repo.Git, sh).Run(ctx, f.input(head, registry.Task{}, ratchetCfg(listCmd)))
		require.Error(t, err)
		assertNoLeftovers(t, f)
	})
	t.Run("good name", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "ratchet", leftover.Ratchet(nil, nil).Name())
	})
}

// cancelAfterBase cancels the context once the base command has run, then fails.
type cancelAfterBase struct {
	cancel context.CancelFunc
	dir    string
}

func (c cancelAfterBase) Run(ctx context.Context, dir, command string) (cmdx.Result, error) {
	res, err := cmdx.Sh{}.Run(ctx, dir, command)
	if dir != c.dir {
		c.cancel()
	}
	if err != nil {
		return res, err
	}
	return res, ctx.Err()
}

func TestRatchetIgnoresMovedLineNumbers(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"src/a.go", "Makefile", "src/.env"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			repo := testrepo.New(t)
			repo.Write(file, "package a\n// TODO one\n")
			base := repo.Commit("add a", file)
			repo.Write(file, "package a\n\n\n// TODO one\n")
			moved := repo.Commit("move the finding down", file)
			repo.Write(file, "package a\n\n\n// TODO one\n// TODO one\n")
			doubled := repo.Commit("add a second finding", file)

			command := "grep -n TODO " + file + " | sed 's|^|" + file + ":|' || true"
			run := func(head string) []check.Finding {
				t.Helper()
				repo.Run("checkout", "-q", "--detach", head)
				findings, err := leftover.Ratchet(repo.Git, cmdx.Sh{Env: repo.Env}).Run(context.Background(), check.Input{
					Config:    &config.Config{Ratchet: []string{command}},
					Dir:       repo.Dir,
					CommonDir: filepath.Join(repo.Dir, ".git"),
					BaseTip:   base,
					Head:      head,
				})
				require.NoError(t, err)
				return findings
			}

			assert.Empty(t, run(moved), "a finding that only moved is not new")
			assert.Len(t, run(doubled), 1, "a second identical finding is new")
		})
	}
}

func TestRatchetBaseTreeOutsideGitDir(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]string{"list.txt": "a\n"})
	head := f.commit(map[string]string{"list.txt": "a\nb\n"})
	sh := &countingSh{}

	_, err := leftover.Ratchet(f.repo.Git, sh).Run(context.Background(), f.input(head, registry.Task{}, ratchetCfg(listCmd)))

	require.NoError(t, err)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	require.NotEmpty(t, sh.dirs)
	baseDir := sh.dirs[0]
	assert.NotContains(t, strings.Split(filepath.ToSlash(baseDir), "/"), ".git")
	assert.Equal(t, queue.LandRoot(filepath.Join(f.repo.Dir, ".git")), filepath.Dir(baseDir))
	assert.True(t, strings.HasPrefix(filepath.Base(baseDir), "_ratchet-"+f.tip[:12]), baseDir)
	assertNoLeftovers(t, f)
}

func TestRatchetBaseRunThatCouldNotRun(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		cmd     string
		wantErr string
		want    []string
	}{
		{name: "bad command not found", cmd: "no-such-ratchet-tool", wantErr: "could not run (exit 127)"},
		{name: "bad command not executable", cmd: "./list.txt", wantErr: "could not run (exit 126)"},
		{name: "edge silent failure is used but not cached", cmd: "grep -n b list.txt", want: []string{"2:b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, map[string]string{"list.txt": "a\n"})
			head := f.commit(map[string]string{"list.txt": "a\nb\n"})
			got, err := leftover.Ratchet(f.repo.Git, cmdx.Sh{}).Run(context.Background(), f.input(head, registry.Task{}, ratchetCfg(tt.cmd)))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.want, nilIfEmpty(details(got)))
			files, err := filepath.Glob(filepath.Join(f.repo.Dir, ".git", "collab", "ratchet", "cache", "*"))
			require.NoError(t, err)
			assert.Empty(t, files)
			assertNoLeftovers(t, f)
		})
	}
}

func TestRatchetCommandPastGateTimeout(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		cmd     string
		wantErr string
	}{
		{name: "bad base run", cmd: "sleep 30", wantErr: "base run"},
		{name: "bad head run", cmd: "if grep -q b list.txt; then sleep 30; fi", wantErr: "head run"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, map[string]string{"list.txt": "a\n"})
			head := f.commit(map[string]string{"list.txt": "a\nb\n"})
			cfg := &config.Config{Ratchet: []string{tt.cmd}, GateTimeout: 2 * time.Second}

			start := time.Now()
			_, err := leftover.Ratchet(f.repo.Git, cmdx.Sh{}).Run(context.Background(), f.input(head, registry.Task{}, cfg))

			require.ErrorContains(t, err, tt.wantErr)
			require.ErrorContains(t, err, "timed out after 2s")
			assert.Less(t, time.Since(start), 25*time.Second)
			assertNoLeftovers(t, f)
		})
	}
}
