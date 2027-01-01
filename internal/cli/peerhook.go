package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/hook"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/spawn"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const (
	subSessionStart = "session-start"
	subPrompt       = "prompt"
	subStop         = "stop"
	subSessionEnd   = "session-end"
	subStopFailure  = "stop-failure"

	hookEventSessionStart = "SessionStart"
	hookEventPrompt       = "UserPromptSubmit"

	// sourceCompact is the SessionStart source of a compaction, which can happen mid-turn.
	sourceCompact = "compact"
	// sourceClear is that of /clear, which only a user types.
	sourceClear = "clear"
	// sourceResume is that of /resume. It and /clear are also SessionEnd reasons.
	sourceResume = "resume"

	messagingSocketEnv = "CLAUDE_CODE_MESSAGING_SOCKET"
)

// peerHookInput is the part of the Claude Code session hook input that collab reads.
type peerHookInput struct {
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
	Error     string `json:"error"`
	Source    string `json:"source"`
	// Reason says why a session ended.
	Reason string `json:"reason"`
	// TranscriptPath goes to a session that takes work over.
	TranscriptPath string `json:"transcript_path"`
	// BackgroundTasks is the work that still runs when the Stop hook fires.
	BackgroundTasks []json.RawMessage `json:"background_tasks"`
	SessionCrons    []json.RawMessage `json:"session_crons"`
}

type contextOutput struct {
	HookSpecificOutput contextBody `json:"hookSpecificOutput"`
}

type contextBody struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

// peerSession is the session a hook runs for.
type peerSession struct {
	store *peers.Store
	in    peerHookInput
	dir   string
	repo  gitx.Repo
}

// peerHook keeps the record of the session current. It always exits 0: a broken record or repository must not stop a session.
func (a *app) peerHook(ctx context.Context, event string) int {
	limit := int64(maxHookInputBytes)
	if event == subPrompt {
		limit = maxToolInputBytes // the input carries the whole prompt
	}
	data, err := io.ReadAll(io.LimitReader(a.env.Stdin, limit))
	if err != nil {
		return a.warn(err)
	}
	var in peerHookInput
	if json.Unmarshal(data, &in) != nil {
		return ExitOK
	}
	dir := a.env.Dir
	if in.Cwd != "" {
		dir = existingDir(a.absPath(in.Cwd))
	}
	repo, err := gitx.Discover(ctx, a.env.Git, dir)
	if errors.Is(err, gitx.ErrNotRepo) {
		return ExitOK
	}
	if err != nil {
		return a.warn(err)
	}
	s := peerSession{store: peers.NewStore(repo.CommonDir), in: in, repo: repo, dir: dir}
	if err := a.runPeerHook(ctx, event, s); err != nil {
		return a.warn(err)
	}
	return ExitOK
}

// existingDir returns dir, or its nearest parent that exists. A landing removes the worktree of a
// session before the last stop of that session, and the hook must still find the repository.
func existingDir(dir string) string {
	for {
		_, err := os.Stat(dir)
		parent := filepath.Dir(dir)
		if !errors.Is(err, fs.ErrNotExist) || parent == dir {
			return dir
		}
		dir = parent
	}
}

func (a *app) runPeerHook(ctx context.Context, event string, s peerSession) error {
	// An entry can always leave, so these two skip the opt-in check.
	switch event {
	case subSessionEnd:
		return a.endPeer(s)
	case subStop:
		return a.stopPeer(ctx, s)
	}
	_, enabled, err := a.peersEnabled(ctx, s)
	if err != nil || !enabled {
		return errors.Join(err, a.revokePeer(s))
	}
	handoff, err := peers.HandoffOptedIn(ctx, a.env.Git, s.dir, peers.ConfigDir(a.env.Getenv))
	if err != nil {
		return errors.Join(err, a.revokePeer(s))
	}
	if event == subStopFailure {
		return a.stopFailure(ctx, s, handoff)
	}
	return a.announcePeers(ctx, event, s, handoff)
}

// endPeer removes the record. /clear and /resume keep the process, so the record stays,
// not idle, for the next session start to read and replace.
func (a *app) endPeer(s peerSession) error {
	if s.in.Reason != sourceClear && s.in.Reason != sourceResume {
		return s.store.Remove(s.in.SessionID)
	}
	p, ok, err := s.store.Get(s.in.SessionID)
	if err != nil || !ok {
		return err
	}
	p.IdleSince, p.UpdatedAt = time.Time{}, a.env.Now()
	return s.store.Put(p)
}

// sameProcess returns the record that an earlier session of this socket left behind.
func sameProcess(store *peers.Store, socket string) (peers.Peer, bool, error) {
	live, err := store.Live()
	i := slices.IndexFunc(live, func(p peers.Peer) bool { return p.Socket == socket })
	if err != nil || i < 0 {
		return peers.Peer{}, false, err
	}
	return live[i], true, nil
}

// stopFailure marks the session unavailable. A takeover moves its tasks first, because a reap
// releases the tasks of an unavailable receiver. A spawned session that ran out then ends.
func (a *app) stopFailure(ctx context.Context, s peerSession, handoff bool) error {
	if !takesOver(s.in.Error) {
		if s.in.Error != "oauth_org_not_allowed" {
			return nil
		}
		return a.markPeer(s, s.in.Error, handoff)
	}
	ctx, cancel := context.WithTimeout(ctx, takeoverTimeout)
	defer cancel()
	// Before the takeover: the session must not count against the spawn limit of its own tasks.
	p, spawned, spentErr := a.markSpent(ctx, s)
	launch := func(context.Context) error { return nil }
	var moveErr error
	if handoff {
		launch, moveErr = a.takeover(ctx, s)
	}
	markErr := a.markPeer(s, s.in.Error, handoff)
	launchErr := launch(ctx)
	var endErr error
	if spawned && markErr == nil {
		endErr = a.endSpent(ctx, s, p.SessionID)
	}
	return errors.Join(spentErr, moveErr, markErr, launchErr, endErr)
}

// markSpent takes a spawned session that ran out from the spawn limit.
func (a *app) markSpent(ctx context.Context, s peerSession) (peers.Peer, bool, error) {
	p, ok, err := s.store.Get(s.in.SessionID)
	if err != nil || !ok || !p.Spawned {
		return p, false, err
	}
	return p, true, task.SetSpent(ctx, a.taskDeps(s.repo.CommonDir), p, true)
}

// endSpent releases what stayed with a spawned session that ran out, and starts its retire.
func (a *app) endSpent(ctx context.Context, s peerSession, session string) error {
	_, reapErr := a.reapOffers(ctx, s.repo.CommonDir)
	p, ok, err := s.store.Get(session)
	if err != nil || !ok {
		return errors.Join(reapErr, err)
	}
	// No stop follows a failed turn, so the session waits from now on.
	p.IdleSince, p.Waiting = a.env.Now(), len(s.in.BackgroundTasks) > 0 || len(s.in.SessionCrons) > 0
	if err := s.store.Put(p); err != nil {
		return errors.Join(reapErr, err)
	}
	return errors.Join(reapErr, a.startRetire(s, p))
}

// peersEnabled reports whether the account opted in and the base branch holds the config, and lists the tasks.
func (a *app) peersEnabled(ctx context.Context, s peerSession) ([]registry.Task, bool, error) {
	optedIn, err := peers.OptedIn(ctx, a.env.Git, s.dir, peers.ConfigDir(a.env.Getenv))
	if err != nil || !optedIn {
		return nil, false, err
	}
	tasks, err := openRegistry(s.repo.CommonDir).List()
	if err != nil {
		return nil, false, fmt.Errorf("list tasks: %w", err)
	}
	err = a.baseEnabled(ctx, s, tasks)
	if errors.Is(err, config.ErrNotEnabled) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return tasks, true, nil
}

// baseEnabled succeeds when the base branch holds the config.
// With no live task the checked-out copy only names the base, so the copy on that branch decides.
func (a *app) baseEnabled(ctx context.Context, s peerSession, tasks []registry.Task) error {
	cfg, base, err := hook.BaseConfig(ctx, a.env.Git, s.dir, s.repo.Branch, tasks)
	if err != nil || registry.PinnedBase(tasks) != "" || cfg.Base == base {
		return err
	}
	_, _, err = hook.BaseConfig(ctx, a.env.Git, s.dir, cfg.Base, nil)
	return err
}

// revokePeer makes an existing record ineligible: a hook that cannot confirm the opt-ins must not leave it idle with handoff on.
func (a *app) revokePeer(s peerSession) error {
	p, ok, err := s.store.Get(s.in.SessionID)
	if err != nil || !ok {
		return err
	}
	p.Handoff, p.IdleSince, p.UpdatedAt = false, time.Time{}, a.env.Now()
	return s.store.Put(p)
}

// markPeer records the failure of a session that has a record.
func (a *app) markPeer(s peerSession, failure string, handoff bool) error {
	p, ok, err := s.store.Get(s.in.SessionID)
	if err != nil || !ok {
		return err
	}
	p.Unavailable, p.Handoff, p.UpdatedAt = failure, handoff, a.env.Now()
	return s.store.Put(p)
}

// stopPeer clears the failure of a session that has a record, and marks it idle when no background task runs.
// It writes even when the handoff check fails, with handoff off.
func (a *app) stopPeer(ctx context.Context, s peerSession) error {
	p, ok, err := s.store.Get(s.in.SessionID)
	if err != nil || !ok {
		return err
	}
	handoff, handoffErr := a.handoffAllowed(ctx, s)
	now := a.env.Now()
	p.Unavailable, p.Handoff, p.UpdatedAt, p.IdleSince = "", handoff, now, time.Time{}
	if len(s.in.BackgroundTasks) == 0 {
		p.IdleSince = now
	}
	p.Waiting = len(s.in.BackgroundTasks) > 0 || len(s.in.SessionCrons) > 0
	err = s.store.Put(p)
	// Not only after a failure: /clear and /resume build a record that forgot it.
	if err == nil && p.Spawned {
		err = task.SetSpent(ctx, a.taskDeps(s.repo.CommonDir), p, false)
	}
	// Reap after the record is current, so this session does not look unavailable.
	_, rerr := a.reapOffers(ctx, s.repo.CommonDir)
	if err == nil {
		err = a.startRetire(s, p)
	}
	if err == nil {
		err = a.closeIdle(ctx, s, p)
	}
	return errors.Join(handoffErr, err, rerr)
}

// blockOutput makes the session take one more turn.
type blockOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

// closeIdle handles the stop of a spawned session with unfinished offered work, when the base
// branch sets handoff.close_idle_after. The first stop makes the session tell its coordinator,
// because collab sends no message. The next one starts the wait.
func (a *app) closeIdle(ctx context.Context, s peerSession, p peers.Peer) error {
	if !p.Spawned || p.Waiting || p.IdleSince.IsZero() {
		return nil
	}
	deps := a.taskDeps(s.repo.CommonDir)
	limits, err := task.Limits(ctx, deps, s.dir)
	if err != nil || limits.CloseIdleAfter == 0 {
		return err
	}
	o, ok, err := task.Idle(deps, p)
	if err != nil || !ok {
		return err
	}
	if p.Asked {
		return a.detachRetire(s, p, limits.CloseIdleAfter, "--idle")
	}
	p.Asked, p.IdleSince = true, time.Time{}
	if err := s.store.Put(p); err != nil {
		return err
	}
	return json.NewEncoder(a.env.Stdout).Encode(blockOutput{Decision: "block", Reason: fmt.Sprintf(
		"collab: task %q is not submitted. If the work is complete, commit and run `collab submit`. "+
			"If not, send one SendMessage to your coordinator %s at uds:%s: what is done, what is left, why you "+
			"stop, and that this session closes in %s unless it answers. Then end your turn.",
		o.Task, o.FromLabel, o.Socket, limits.CloseIdleAfter)})
}

// handoffAllowed reports whether every opt-in that handoff needs holds.
func (a *app) handoffAllowed(ctx context.Context, s peerSession) (bool, error) {
	_, enabled, err := a.peersEnabled(ctx, s)
	if err != nil || !enabled {
		return false, err
	}
	return peers.HandoffOptedIn(ctx, a.env.Git, s.dir, peers.ConfigDir(a.env.Getenv))
}

// selfRecord is the new record of the session. known reports whether p holds its earlier one.
func (a *app) selfRecord(event string, s peerSession, p peers.Peer, known bool, socket string, handoff bool) peers.Peer {
	self := peers.Peer{SessionID: s.in.SessionID}
	switch {
	case known && event == subPrompt:
		self = p
		self.Asked = false
	case known:
		self.Shown, self.Away, self.Used = p.Shown, p.Away, p.Used
	}
	self.Used = self.Used || event == subPrompt || s.in.Source == sourceClear
	self.Label = peers.Label(peers.ConfigDir(a.env.Getenv), s.in.SessionID)
	now := a.env.Now()
	self.Socket, self.UpdatedAt, self.Handoff = socket, now, handoff
	// A relative directory would make the whole record invalid.
	if self.Account = peers.ConfigDir(a.env.Getenv); spawn.ValidDir(self.Account) != nil {
		self.Account = ""
	}
	// A new session waits for its user; a prompt makes it busy. A compaction changes neither.
	switch {
	case event != subSessionStart:
		self.IdleSince = time.Time{}
	case s.in.Source == sourceCompact:
		self.IdleSince, self.Waiting = p.IdleSince, p.Waiting
	default:
		self.IdleSince = now
	}
	return self
}

// announcePeers records the session and prints the context about the others.
// prompt prints it only when it differs from what the session got last.
// Both events void an earlier list that no longer holds: after compaction the session still has it.
func (a *app) announcePeers(ctx context.Context, event string, s peerSession, handoff bool) (err error) {
	socket := a.env.Getenv(messagingSocketEnv)
	if socket == "" {
		return nil
	}
	p, ok, readErr := s.store.Get(s.in.SessionID)
	if readErr != nil && event == subPrompt {
		return readErr
	}
	self := a.selfRecord(event, s, p, ok, socket, handoff)
	var bindErr error
	if event == subSessionStart {
		self.Spawned, bindErr = a.bindSpawn(ctx, s, self)
		self.Spawned = self.Spawned || ok && p.Spawned
		if !ok {
			// What the user set stays with the process.
			old, found, err := sameProcess(s.store, socket)
			if err != nil {
				return err
			}
			if found {
				self.Away, self.Used, self.Spawned = old.Away, self.Used || old.Used, self.Spawned || old.Spawned
			}
		}
	}
	// Put first: it drops an earlier record of this socket, which must not show as a peer.
	if err := s.store.Put(self); err != nil {
		return err
	}
	offers, rerr := a.reapOffers(ctx, s.repo.CommonDir)
	// The caller prints one warning. readErr is that of a broken record that session-start replaced.
	defer func() { err = errors.Join(readErr, bindErr, rerr, err) }()
	// List after the reap, which can release a claim.
	tasks, err := openRegistry(s.repo.CommonDir).List()
	if err != nil {
		return fmt.Errorf("list tasks: %w", err)
	}
	live, err := s.store.Live()
	if err != nil {
		return err
	}
	others := slices.DeleteFunc(live, func(p peers.Peer) bool { return p.SessionID == self.SessionID })
	// Peers that the list cannot vouch for are not shown.
	list, listErr := a.offloadList(s.repo)
	if listErr != nil {
		others, rerr = nil, errors.Join(rerr, listErr)
	}
	others = peers.Visible(self, others, list)
	claims := slices.DeleteFunc(tasks, func(t registry.Task) bool { return !t.State.Live() })
	text := peers.Render(self, others, claims, handoffNotes(offers, self.SessionID, self.Socket, a.env.Now()))
	var shown string
	if text != "" {
		sum := sha256.Sum256([]byte(text))
		shown = hex.EncodeToString(sum[:])
	}
	unchanged := shown == self.Shown
	if !unchanged {
		self.Shown = shown
		if err := s.store.Put(self); err != nil {
			return err
		}
	}
	if unchanged && (event == subPrompt || text == "") {
		return nil
	}
	if text == "" {
		text = peers.NoPeers
	}
	name := hookEventPrompt
	if event == subSessionStart {
		name = hookEventSessionStart
	}
	a.writeHookOutput(contextOutput{HookSpecificOutput: contextBody{HookEventName: name, AdditionalContext: text}})
	return nil
}
