package queue

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/lukaszraczylo/agent-collab/internal/keep"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const keptDir = "kept"

// keepIgnored moves the ignored files that a keep prefix covers out of the task worktree. It
// returns the directory that holds them, which is empty when nothing moved. The directory is
// set even when a later move fails.
func (l *lander) keepIgnored(ctx context.Context, t registry.Task, prefixes []string) (string, error) {
	if len(prefixes) == 0 {
		return "", nil
	}
	moves, _, err := keep.Split(ctx, l.o.Git, t.Worktree, prefixes)
	if err != nil {
		return "", fmt.Errorf("list ignored files: %w", err)
	}
	return keep.Move(filepath.Join(l.commonDir, collabDir, keptDir), t.ID, t.Worktree, moves)
}

func moveTree(src, dst string) error { return keep.MoveTree(src, dst) }

func copyFile(src, dst string, perm fs.FileMode) error { return keep.CopyFile(src, dst, perm) }
