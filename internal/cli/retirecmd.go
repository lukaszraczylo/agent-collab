package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

// retireAfter leaves the user and the peers time to reach a finished session.
const retireAfter = 120 * time.Second

func (a *app) retireCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("retire")
	session := fs.String("session", "", "`id` of the session to end")
	after := fs.Duration("after", retireAfter, "how long the session must stay idle first")
	idle := fs.Bool("idle", false, "also end a session that holds unfinished offered work, and release that work")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) > 0 || *session == "" {
		return a.usageError("retire needs --session <id> and takes no other argument")
	}
	err := a.retire(ctx, *session, *after, *idle)
	switch {
	case errors.Is(err, task.ErrKeep):
		a.printf(a.env.Stdout, "%s\n", oneLine(err.Error()))
	case err != nil:
		return a.fail(err)
	default:
		a.printf(a.env.Stdout, "ended session %s\n", *session)
	}
	return ExitOK
}

func (a *app) retire(ctx context.Context, session string, after time.Duration, idle bool) error {
	repo, err := gitx.Discover(ctx, a.env.Git, a.env.Dir)
	if err != nil {
		return fmt.Errorf("locate repository: %w", err)
	}
	store := peers.NewStore(repo.CommonDir)
	read := func() (peers.Peer, error) {
		p, ok, err := store.Get(session)
		switch {
		case err != nil:
			return p, err
		case !ok:
			return p, fmt.Errorf("%w: it has no record", task.ErrKeep)
		case p.IdleSince.IsZero() || p.Waiting:
			return p, fmt.Errorf("%w: it works or waits for its own work", task.ErrKeep)
		}
		return p, nil
	}
	first, err := read()
	if err != nil {
		return err
	}
	if err := a.env.Exec.Wait(ctx, after); err != nil {
		return err
	}
	current := func() (peers.Peer, error) {
		p, err := read()
		if err == nil && !p.IdleSince.Equal(first.IdleSince) {
			err = fmt.Errorf("%w: it worked in the meantime", task.ErrKeep)
		}
		return p, err
	}
	check := func(p peers.Peer, started task.Process) error {
		pid, ok := peers.PID(p.Socket)
		// Terminate refuses it, which must show before the session is marked and its task released.
		if ok && pid <= 1 {
			return fmt.Errorf("%w: process %d cannot be ended", task.ErrKeep, pid)
		}
		if ok {
			now, err := a.identify(ctx, pid)
			if err == nil && isClaude(now.Args) && started.Matches(now) {
				return nil
			}
		}
		return fmt.Errorf("%w: the process of its socket is not the one that started", task.ErrKeep)
	}
	return task.Retire(ctx, a.taskDeps(repo.CommonDir), current, check, func(p peers.Peer) error {
		// Without the idle mark no session offers it work while it ends.
		p.IdleSince, p.UpdatedAt = time.Time{}, a.env.Now()
		if err := store.Put(p); err != nil {
			return err
		}
		pid, _ := peers.PID(p.Socket)
		return a.env.Exec.Terminate(pid)
	}, idle)
}

// retireFinished starts a retire for each idle spawned session whose work ended.
func (a *app) retireFinished(ctx context.Context, commonDir string) error {
	store := peers.NewStore(commonDir)
	live, err := store.Live()
	if err != nil || !slices.ContainsFunc(live, func(p peers.Peer) bool { return p.Spawned }) {
		return err
	}
	// The offer of a landed task must close before it can stop keeping its receiver.
	_, reapErr := a.reapOffers(ctx, commonDir)
	s := peerSession{store: store, repo: gitx.Repo{CommonDir: commonDir}}
	failed := []error{reapErr}
	for _, p := range live {
		failed = append(failed, a.startRetire(s, p))
	}
	return errors.Join(failed...)
}

// identify reads what tells the process of pid from a later one with the same pid.
func (a *app) identify(ctx context.Context, pid int) (task.Process, error) {
	started, err := a.env.Exec.Output(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	if err != nil {
		return task.Process{}, err
	}
	_, args, err := a.process(ctx, pid)
	if err != nil {
		return task.Process{}, err
	}
	return task.Process{Started: strings.TrimSpace(started), Args: args}, nil
}

// startRetire starts a detached retire when collab started the session of p and its work ended.
func (a *app) startRetire(s peerSession, p peers.Peer) error {
	if !p.Spawned || p.Waiting || p.IdleSince.IsZero() {
		return nil
	}
	done, err := task.Finished(a.taskDeps(s.repo.CommonDir), p)
	if err != nil || !done {
		return err
	}
	return a.detachRetire(s, p, retireAfter)
}

// detachRetire starts a retire of p that outlives this command.
func (a *app) detachRetire(s peerSession, p peers.Peer, after time.Duration, flags ...string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find collab: %w", err)
	}
	// The worktree of the session can be gone when the wait ends.
	dir := s.repo.CommonDir
	if filepath.Base(dir) == gitDirName {
		dir = filepath.Dir(dir)
	}
	argv := []string{self, "retire", "--session", p.SessionID, "--after", after.String()}
	return a.env.Exec.Detach(dir, append(argv, flags...))
}
