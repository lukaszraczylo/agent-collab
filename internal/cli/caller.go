package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/spawn"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const (
	// maxLineage bounds the walk up the process tree.
	maxLineage     = 64
	claudeName     = "claude"
	claudeVersions = "/claude/versions/"
	nodeName       = "node"
)

var errNotCaller = errors.New("this command does not run under the claude process of its session")

// caller is the claude process that a command runs under. It is read while the command is
// still a descendant of that process, so a detached launch can take it along.
type caller struct {
	args []string
}

// verifyCaller requires that the nearest claude above this process is the one that names the
// socket of self: a session, or a claude that it starts, can set the socket variable to that of
// another. It marks self as spawned when collab started any process above this one.
func (a *app) verifyCaller(ctx context.Context, commonDir string, self *peers.Peer) (caller, error) {
	want, ok := peers.PID(self.Socket)
	if !ok {
		return caller{}, fmt.Errorf("%w: the socket %q names no process", errNotCaller, self.Socket)
	}
	nearest, args, lineage, err := a.ancestors(ctx)
	if err != nil {
		return caller{}, fmt.Errorf("%w: %w", errNotCaller, err)
	}
	found := caller{args: args}
	if nearest != want {
		return caller{}, fmt.Errorf("%w: process %d is not the nearest claude above this command", errNotCaller, want)
	}
	spawned, err := task.SpawnedProcess(a.taskDeps(commonDir), lineage)
	if err != nil {
		return caller{}, err
	}
	// The variable and the record cover a session that the process tree no longer shows.
	self.Spawned = self.Spawned || spawned || a.env.Getenv(spawn.SpawnEnv) != ""
	return found, nil
}

// ancestors walks up from this process and returns the nearest claude above it, with its argv,
// and every pid on the way.
func (a *app) ancestors(ctx context.Context) (nearest int, claude []string, lineage []int, err error) {
	// Process 1 counts: in a container it can be claude.
	for pid, depth := a.env.PID, 0; pid > 0 && depth < maxLineage; depth++ {
		parent, args, err := a.process(ctx, pid)
		if err != nil {
			// The processes above the claude one can belong to another user.
			if nearest != 0 {
				break
			}
			return 0, nil, nil, err
		}
		if nearest == 0 && depth > 0 && isClaude(args) {
			nearest, claude = pid, args
		}
		lineage = append(lineage, pid)
		pid = parent
	}
	return nearest, claude, lineage, nil
}

// process returns the parent and the argv of pid, split at spaces.
func (a *app) process(ctx context.Context, pid int) (parent int, args []string, err error) {
	out, err := a.env.Exec.Output(ctx, "ps", "-ww", "-o", "ppid=,args=", "-p", strconv.Itoa(pid))
	if err != nil {
		return 0, nil, err
	}
	fields := strings.Fields(out)
	if len(fields) < 2 {
		return 0, nil, fmt.Errorf("ps shows no process %d", pid)
	}
	if parent, err = strconv.Atoi(fields[0]); err != nil {
		return 0, nil, fmt.Errorf("read the parent of process %d: %w", pid, err)
	}
	return parent, fields[1:], nil
}

// isClaude reports whether args is the command line of Claude Code.
func isClaude(args []string) bool {
	switch name := filepath.Base(args[0]); {
	case name == claudeName, strings.Contains(args[0], claudeVersions):
		return true
	case name == nodeName && len(args) > 1:
		return strings.Contains(args[1], claudeName)
	}
	return false
}
