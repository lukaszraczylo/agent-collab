package hook_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/hook"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

// git decides what each flag list does; the guard must agree with it.
func TestWorktreeAddDirsDetachFlagsMatchGit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, flags := range []string{
		"--detach",
		"-d",
		"--d",
		"--det",
		"--no-detach",
		"--detach --no-detach",
		"--no-detach --detach",
		"-d --no-detach",
		"--no-detach -d",
		"-fd --no-det",
		"--det --no-d",
		"--no-d --det",
		"--detach --no-detach --detach",
		"--lock --reason --detach",
		"--lock --reas --detach",
		"--lock --rea -d",
		"--lock --reas=x --detach",
	} {
		t.Run(flags, func(t *testing.T) {
			t.Parallel()
			r := testrepo.New(t)
			wt := filepath.Join(t.TempDir(), "wt")
			args := append([]string{"worktree", "add"}, strings.Fields(flags)...)
			_, err := r.Git.Run(ctx, r.Dir, append(args, wt)...)
			require.NoError(t, err)
			_, err = r.Git.Run(ctx, wt, "symbolic-ref", "-q", "HEAD")
			detached := gitx.ExitCode(err) == 1
			if !detached {
				require.NoError(t, err)
			}

			dirs := hook.WorktreeAddDirs("git worktree add "+flags+" ../w", "/repo")

			assert.Equal(t, detached, len(dirs) == 0, "git detached: %v, guard dirs: %v", detached, dirs)
		})
	}
}
