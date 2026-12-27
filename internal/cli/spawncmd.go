package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/offload"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/spawn"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const (
	spawnPrompt = "Run: collab handoff accept %s"
	gitDirName  = ".git"
	homeEnv     = "HOME"
)

var errNoSpawnOptIn = errors.New("add the configuration directory of this session and of the new one " +
	"to git config collab.spawn, collab.peers and collab.handoff")

// spawner holds what a new session takes over from the session that starts it. It prints
// nothing, so a command and a hook can both use it.
type spawner struct {
	launcher spawn.Launcher
	caller   string   // account of the calling session
	home     string   // decides which account is the default one
	dir      string   // where the new session starts
	accounts []string // accounts that can spawn and be spawned
	flags    []string
}

// newSpawner checks everything a spawn needs, so that a refusal leaves no task behind.
// from is the verified process that supplies the flags.
func (a *app) newSpawner(ctx context.Context, repo gitx.Repo, self peers.Peer, from caller) (spawner, error) {
	if self.Spawned {
		return spawner{}, task.ErrSpawned
	}
	return a.spawnerFor(ctx, repo, self, from)
}

// spawnerFor is newSpawner without the refusal of a spawned session, for a takeover.
func (a *app) spawnerFor(ctx context.Context, repo gitx.Repo, self peers.Peer, from caller) (spawner, error) {
	accounts, err := peers.SpawnAccounts(ctx, a.env.Git, a.env.Dir)
	if err != nil {
		return spawner{}, err
	}
	s := spawner{caller: peers.ConfigDir(a.env.Getenv), home: a.env.Getenv(homeEnv), dir: a.env.Dir}
	if !slices.Contains(accounts, s.caller) {
		return spawner{}, errNoSpawnOptIn
	}
	list, err := a.allowedSession(repo, self)
	if err != nil {
		return spawner{}, err
	}
	s.accounts = list.Filter(accounts)
	// The main checkout is the folder that the accounts are most likely to trust already.
	if filepath.Base(repo.CommonDir) == gitDirName {
		s.dir = filepath.Dir(repo.CommonDir)
	}
	if s.launcher, err = spawn.Terminal(a.env.Getenv, a.env.Exec); err != nil {
		return spawner{}, err
	}
	s.flags, err = spawn.Flags(from.args)
	return s, err
}

// offloadList returns the accounts that can take work from the repository of repo.
func (a *app) offloadList(repo gitx.Repo) (offload.List, error) {
	dir := repo.CommonDir
	// The rules name the main checkout; a bare repository has none.
	if filepath.Base(dir) == gitDirName {
		dir = filepath.Dir(dir)
	}
	return offload.Load(a.env.Getenv, dir)
}

// allowedList is offloadList for a command that the account configDir must be allowed to run.
func (a *app) allowedList(repo gitx.Repo, configDir string) (offload.List, error) {
	list, err := a.offloadList(repo)
	if err == nil && !list.Allows(configDir) {
		err = fmt.Errorf("%q: %w", configDir, offload.ErrNotAllowed)
	}
	return list, err
}

// allowedSession is allowedList for the account of this command and for the one that the session
// recorded, which the command cannot replace.
func (a *app) allowedSession(repo gitx.Repo, self peers.Peer) (offload.List, error) {
	list, err := a.allowedList(repo, peers.ConfigDir(a.env.Getenv))
	if err == nil && self.Account != "" && !list.Allows(self.Account) {
		err = fmt.Errorf("%q: %w", self.Account, offload.ErrNotAllowed)
	}
	return list, err
}

// open starts the session of sp. A failure drops the spawn; a new offer releases its task, a
// moved task goes back.
func (s spawner) open(ctx context.Context, deps task.Deps, sp task.Spawn, prompt string) error {
	argv, err := spawn.Command(spawn.Session{
		ConfigDir: sp.Account, Home: s.home, Token: sp.Token, Flags: s.flags, Prompt: prompt,
	})
	if err == nil {
		err = s.launcher.Launch(ctx, s.dir, argv)
	}
	if err != nil {
		return errors.Join(err, task.AbortSpawn(context.WithoutCancel(ctx), deps, sp))
	}
	return nil
}

// spawnOffer offers the task to a new session, because noPeer says that no session is idle.
func (a *app) spawnOffer(ctx context.Context, deps task.Deps, in task.HandoffInput, self peers.Peer, live []peers.Peer,
	from caller, noPeer error,
) int {
	const fallback = "do the work yourself in this session"
	repo, err := gitx.Discover(ctx, a.env.Git, a.env.Dir)
	if err != nil {
		return a.fail(fmt.Errorf("locate repository: %w", err))
	}
	s, err := a.newSpawner(ctx, repo, self, from)
	switch {
	case errors.Is(err, errNoSpawnOptIn):
		return a.fail(fmt.Errorf("%w; %s", noPeer, fallback))
	case err != nil:
		return a.fail(fmt.Errorf("%w and no new session can start: %w; %s", noPeer, err, fallback))
	}
	offer, t, sp, err := task.HandoffSpawn(ctx, deps, a.env.Dir, in, self, live, func(pending []string) (string, bool) {
		return spawn.PickAccount(s.accounts, s.caller, live, pending)
	})
	if err != nil {
		return a.fail(fmt.Errorf("%w and no new session can start: %w; %s", noPeer, err, fallback))
	}
	if err := s.open(ctx, deps, sp, fmt.Sprintf(spawnPrompt, offer.Task)); err != nil {
		outcome := "was released"
		if offer.Previous != "" {
			outcome = "is yours again"
		}
		return a.fail(fmt.Errorf("task %q %s and its worktree kept: %w", offer.Task, outcome, err))
	}
	a.printf(a.env.Stdout, "receiver: a new session of %s in a new pane; it accepts the offer itself and reports back to you\n%s\n",
		sp.Account, ownTaskNote)
	if offer.Previous != "" {
		a.printf(a.env.Stdout, carriedNote+"\n", t.Worktree)
		return ExitOK
	}
	a.warnLooseScope(ctx, t.BaseSHA, t.Scope)
	return ExitOK
}

// spawnCmd opens one session of an account without an offer.
func (a *app) spawnCmd(ctx context.Context, args []string) int {
	pos, code, ok := parse(a.newFlags("spawn"), args)
	if !ok {
		return code
	}
	if len(pos) != 1 {
		return a.usageError("spawn needs exactly one configuration directory")
	}
	if err := a.spawnSession(ctx, filepath.Clean(a.absPath(pos[0]))); err != nil {
		return a.fail(err)
	}
	return ExitOK
}

func (a *app) spawnSession(ctx context.Context, account string) error {
	repo, err := gitx.Discover(ctx, a.env.Git, a.env.Dir)
	if err != nil {
		return fmt.Errorf("locate repository: %w", err)
	}
	live, err := peers.NewStore(repo.CommonDir).Live()
	if err != nil {
		return err
	}
	self, err := a.ownRecord(live)
	if err != nil {
		return err
	}
	from, err := a.verifyCaller(ctx, repo.CommonDir, &self)
	if err != nil {
		return err
	}
	s, err := a.newSpawner(ctx, repo, self, from)
	if err != nil {
		return err
	}
	if _, err := a.allowedList(repo, account); err != nil {
		return err
	}
	if !slices.Contains(s.accounts, account) {
		return fmt.Errorf("%q cannot be spawned: %w", account, errNoSpawnOptIn)
	}
	deps := a.taskDeps(repo.CommonDir)
	sp, err := task.ReserveSpawn(ctx, deps, a.env.Dir, self, account)
	if err != nil {
		return err
	}
	if err := s.open(ctx, deps, sp, ""); err != nil {
		return err
	}
	a.printf(a.env.Stdout, "started a session of %s in a new pane\n", account)
	return nil
}

// bindSpawn reports whether collab started the session that starts now.
func (a *app) bindSpawn(ctx context.Context, s peerSession, self peers.Peer) (bool, error) {
	token := a.env.Getenv(spawn.SpawnEnv)
	if token == "" {
		return false, nil
	}
	// Without the identity of its process the session is never ended.
	var proc task.Process
	var procErr error
	if pid, ok := peers.PID(self.Socket); ok {
		if nearest, _, _, err := a.ancestors(ctx); err != nil {
			procErr = err
		} else if nearest == pid {
			proc, procErr = a.identify(ctx, pid)
		}
	}
	spawned, err := task.BindSpawn(ctx, a.taskDeps(s.repo.CommonDir), token, self, proc)
	return spawned, errors.Join(procErr, err)
}
