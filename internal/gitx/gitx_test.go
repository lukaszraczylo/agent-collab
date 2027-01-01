package gitx_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

func TestExecRun(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	ctx := context.Background()

	t.Run("good trims trailing newlines", func(t *testing.T) {
		t.Parallel()
		out, err := r.Git.Run(ctx, r.Dir, "log", "-1", "--format=%s")
		require.NoError(t, err)
		assert.Equal(t, "initial", out)
	})
	t.Run("good input reaches git with the pinned settings", func(t *testing.T) {
		t.Parallel()
		in, ok := r.Git.(gitx.InputRunner)
		require.True(t, ok)
		got, err := in.RunInput(ctx, r.Dir, "hello\n", "hash-object", "--stdin")
		require.NoError(t, err)
		assert.Equal(t, "ce013625030ba8dba906f756967f9e9ca394464a", got)
		got, err = in.RunInput(ctx, r.Dir, "", "config", "--get", "diff.interHunkContext")
		require.NoError(t, err)
		assert.Equal(t, "0", got)
	})
	t.Run("bad non-zero exit is a typed error", func(t *testing.T) {
		t.Parallel()
		_, err := r.Git.Run(ctx, r.Dir, "rev-parse", "--verify", "refs/heads/nope")
		require.Error(t, err)
		var ge *gitx.Error
		require.ErrorAs(t, err, &ge)
		assert.Equal(t, 128, ge.Code)
		assert.Equal(t, []string{"rev-parse", "--verify", "refs/heads/nope"}, ge.Args)
		assert.Equal(t, 128, gitx.ExitCode(err))
		assert.Contains(t, err.Error(), "exit 128")
	})
	t.Run("bad wrapped error still yields the code", func(t *testing.T) {
		t.Parallel()
		_, err := r.Git.Run(ctx, r.Dir, "rev-parse", "--verify", "refs/heads/nope")
		assert.Equal(t, 128, gitx.ExitCode(fmt.Errorf("outer: %w", err)))
	})
	t.Run("edge ExitCode of foreign error is -1", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, -1, gitx.ExitCode(errors.New("x")))
		assert.Equal(t, -1, gitx.ExitCode(nil))
	})
	t.Run("edge cancelled context returns ctx error", func(t *testing.T) {
		t.Parallel()
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := r.Git.Run(cctx, r.Dir, "status")
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, -1, gitx.ExitCode(err))
	})
	t.Run("edge missing dir is a plain error", func(t *testing.T) {
		t.Parallel()
		_, err := r.Git.Run(ctx, filepath.Join(r.Dir, "absent"), "status")
		require.Error(t, err)
		assert.Equal(t, -1, gitx.ExitCode(err))
	})
}

func TestExecEnvOverridesProcessEnv(t *testing.T) {
	t.Parallel()
	e := gitx.Exec{Env: []string{"GIT_AUTHOR_NAME=Override", "GIT_AUTHOR_EMAIL=override@example.invalid"}}
	out, err := e.Run(context.Background(), t.TempDir(), "var", "GIT_AUTHOR_IDENT")
	require.NoError(t, err)
	assert.Contains(t, out, "Override")
}

func TestDiscover(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	main := testrepo.New(t)
	commonWant := filepath.Join(main.Dir, ".git")

	linked := filepath.Join(main.Dir, ".worktrees", "t1")
	main.Run("worktree", "add", "-b", "agent/t1", linked)

	// Bare layout: <bare>/ holds the repository, <bare>/trees/<name> the checkouts.
	bare := filepath.Join(filepath.Dir(main.Dir), "bare-repo")
	main.RunIn(filepath.Dir(main.Dir), "clone", "--bare", main.Dir, bare)
	bareTree := filepath.Join(bare, "trees", "main")
	main.RunIn(bare, "worktree", "add", bareTree, "main")
	bareTree2 := filepath.Join(bare, "trees", "feat")
	main.RunIn(bare, "worktree", "add", "-b", "agent/feat", bareTree2)
	bareCommon, err := filepath.EvalSymlinks(bare)
	require.NoError(t, err)

	detached := testrepo.New(t)
	detached.Run("checkout", "--detach")

	sub := filepath.Join(main.Dir, "deep", "er")
	main.Write("deep/er/f.txt", "x")

	tests := []struct {
		name string
		dir  string
		want gitx.Repo
	}{
		{name: "good main checkout", dir: main.Dir,
			want: gitx.Repo{Top: main.Dir, CommonDir: commonWant, Branch: "main"}},
		{name: "good linked worktree shares common dir", dir: linked,
			want: gitx.Repo{Top: linked, CommonDir: commonWant, Branch: "agent/t1"}},
		{name: "good subdirectory reports top level", dir: sub,
			want: gitx.Repo{Top: main.Dir, CommonDir: commonWant, Branch: "main"}},
		{name: "good bare worktree on main", dir: bareTree,
			want: gitx.Repo{Top: bareTree, CommonDir: bareCommon, Branch: "main", Bare: true}},
		{name: "good bare worktree on task branch", dir: bareTree2,
			want: gitx.Repo{Top: bareTree2, CommonDir: bareCommon, Branch: "agent/feat", Bare: true}},
		{name: "edge bare repo itself has no top", dir: bare,
			want: gitx.Repo{Top: "", CommonDir: bareCommon, Branch: "main", Bare: true}},
		{name: "edge detached head has no branch", dir: detached.Dir,
			want: gitx.Repo{Top: detached.Dir, CommonDir: filepath.Join(detached.Dir, ".git")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := gitx.Discover(ctx, main.Git, tt.dir)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("good every worktree of a bare clone has one common dir", func(t *testing.T) {
		t.Parallel()
		a, err := gitx.Discover(ctx, main.Git, bareTree)
		require.NoError(t, err)
		b, err := gitx.Discover(ctx, main.Git, bareTree2)
		require.NoError(t, err)
		assert.Equal(t, a.CommonDir, b.CommonDir)
	})
	t.Run("bad outside a repository", func(t *testing.T) {
		t.Parallel()
		_, err := gitx.Discover(ctx, main.Git, t.TempDir())
		require.ErrorIs(t, err, gitx.ErrNotRepo)
	})
	t.Run("bad missing directory is not ErrNotRepo", func(t *testing.T) {
		t.Parallel()
		_, err := gitx.Discover(ctx, main.Git, filepath.Join(main.Dir, "absent"))
		require.Error(t, err)
		assert.NotErrorIs(t, err, gitx.ErrNotRepo)
	})
	t.Run("edge expired context", func(t *testing.T) {
		t.Parallel()
		cctx, cancel := context.WithTimeout(ctx, time.Nanosecond)
		defer cancel()
		<-cctx.Done()
		_, err := gitx.Discover(cctx, main.Git, main.Dir)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

func TestExecCancelLetsGitReleaseLocks(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	started := filepath.Join(t.TempDir(), "started")
	hook := "#!/bin/sh\ntouch " + started + "\nsleep 3\n"
	hookPath := filepath.Join(r.Dir, ".git", "hooks", "pre-commit")
	require.NoError(t, os.WriteFile(hookPath, []byte(hook), 0o700)) // #nosec G306 -- hook must be executable
	r.Write("a.txt", "a\n")
	r.Run("add", "a.txt")

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		_, err := r.Git.Run(ctx, r.Dir, "commit", "-m", "x", "--", "a.txt")
		done <- err
	}()
	require.Eventually(t, func() bool { _, err := os.Stat(started); return err == nil }, 10*time.Second, 10*time.Millisecond)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)

	assert.NoFileExists(t, filepath.Join(r.Dir, ".git", "index.lock"), "git must get SIGINT to remove its lock")
}
