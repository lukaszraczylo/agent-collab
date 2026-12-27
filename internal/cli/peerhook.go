package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/hook"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	subSessionStart = "session-start"
	subPrompt       = "prompt"
	subStop         = "stop"
	subSessionEnd   = "session-end"
	subStopFailure  = "stop-failure"

	hookEventSessionStart = "SessionStart"
	hookEventPrompt       = "UserPromptSubmit"

	messagingSocketEnv = "CLAUDE_CODE_MESSAGING_SOCKET"

	noPeersText = "collab: no other session is active. The earlier peer list is void. " +
		"Claims of a departed session can remain: check `collab status`."
)

// peerHookInput is the part of the Claude Code session hook input that collab reads.
type peerHookInput struct {
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
	Error     string `json:"error"`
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
	data, err := io.ReadAll(io.LimitReader(a.env.Stdin, maxHookInputBytes))
	if err != nil {
		return a.warn(err)
	}
	var in peerHookInput
	if json.Unmarshal(data, &in) != nil {
		return ExitOK
	}
	dir := a.env.Dir
	if in.Cwd != "" {
		dir = a.absPath(in.Cwd)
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

func (a *app) runPeerHook(ctx context.Context, event string, s peerSession) error {
	// An entry can always leave, so these two skip the opt-in check.
	switch event {
	case subSessionEnd:
		return s.store.Remove(s.in.SessionID)
	case subStop:
		return a.markPeer(s, "")
	}
	optedIn, err := peers.OptedIn(ctx, a.env.Git, s.dir, peers.ConfigDir(a.env.Getenv))
	if err != nil || !optedIn {
		return err
	}
	tasks, err := openRegistry(s.repo.CommonDir).List()
	if err != nil {
		return fmt.Errorf("list tasks: %w", err)
	}
	err = a.baseEnabled(ctx, s, tasks)
	if errors.Is(err, config.ErrNotEnabled) {
		return nil
	}
	if err != nil {
		return err
	}
	if event == subStopFailure {
		switch s.in.Error {
		case "rate_limit", "billing_error", "authentication_failed", "account_on_hold":
			return a.markPeer(s, s.in.Error)
		}
		return nil
	}
	return a.announcePeers(event, s, tasks)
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

// markPeer sets or clears the failure of a session that has a record.
func (a *app) markPeer(s peerSession, failure string) error {
	p, ok, err := s.store.Get(s.in.SessionID)
	if err != nil || !ok || p.Unavailable == failure {
		return err
	}
	p.Unavailable, p.UpdatedAt = failure, a.env.Now()
	return s.store.Put(p)
}

// announcePeers records the session and prints the context about the others.
// prompt prints it only when it differs from what the session got last.
// Both events void an earlier list that no longer holds: after compaction the session still has it.
func (a *app) announcePeers(event string, s peerSession, tasks []registry.Task) error {
	socket := a.env.Getenv(messagingSocketEnv)
	if socket == "" {
		return nil
	}
	self := peers.Peer{SessionID: s.in.SessionID}
	p, ok, readErr := s.store.Get(s.in.SessionID)
	switch {
	case readErr != nil && event == subPrompt:
		return readErr
	case ok && event == subPrompt:
		self = p
	case ok:
		self.Shown = p.Shown
	}
	self.Label = peers.Label(peers.ConfigDir(a.env.Getenv), s.in.SessionID)
	self.Socket, self.UpdatedAt = socket, a.env.Now()
	// Put first: it drops an earlier record of this socket, which must not show as a peer.
	if err := s.store.Put(self); err != nil {
		return err
	}
	// session-start replaced a broken record; warn only now, so a failed Put gives one warning.
	if readErr != nil {
		a.warn(readErr)
	}
	live, err := s.store.Live()
	if err != nil {
		return err
	}
	others := slices.DeleteFunc(live, func(p peers.Peer) bool { return p.SessionID == self.SessionID })
	claims := slices.DeleteFunc(tasks, func(t registry.Task) bool { return !t.State.Live() })
	text := peers.Render(self, others, claims)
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
		text = noPeersText
	}
	name := hookEventPrompt
	if event == subSessionStart {
		name = hookEventSessionStart
	}
	a.writeHookOutput(contextOutput{HookSpecificOutput: contextBody{HookEventName: name, AdditionalContext: text}})
	return nil
}
