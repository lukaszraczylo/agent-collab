package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"text/tabwriter"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
)

const (
	subAway = "away"
	subBack = "back"

	stateIdle        = "idle"
	stateBusy        = "busy"
	stateAway        = "away"
	stateUnavailable = "unavailable"

	answerYes = "yes"
	answerNo  = "no"
)

var errNoOwnRecord = errors.New("this is not a recorded session: run it inside a Claude Code session that the session hooks recorded")

// peersCmd lists the sessions of the repository, or marks the calling one as away or back.
func (a *app) peersCmd(ctx context.Context, args []string) int {
	pos, code, ok := parse(a.newFlags("peers"), args)
	if !ok {
		return code
	}
	if len(pos) > 1 || len(pos) == 1 && pos[0] != subAway && pos[0] != subBack {
		return a.usageError("peers takes away, back or no argument")
	}
	repo, err := gitx.Discover(ctx, a.env.Git, a.env.Dir)
	if err != nil {
		return a.fail(fmt.Errorf("locate repository: %w", err))
	}
	store := peers.NewStore(repo.CommonDir)
	live, err := store.Live()
	if err != nil {
		return a.fail(err)
	}
	if len(pos) == 0 {
		list, err := a.offloadList(repo)
		if err != nil {
			return a.fail(err)
		}
		self := peers.Peer{Account: peers.ConfigDir(a.env.Getenv)}
		return a.listPeers(peers.Visible(self, live, list))
	}
	if err := a.setAway(store, live, pos[0] == subAway); err != nil {
		return a.fail(err)
	}
	return ExitOK
}

func (a *app) listPeers(live []peers.Peer) int {
	if len(live) == 0 {
		a.printf(a.env.Stdout, "no sessions\n")
		return ExitOK
	}
	tw := tabwriter.NewWriter(a.env.Stdout, 0, 0, tabPad, ' ', 0)
	a.printf(tw, "SESSION\tSTATE\tHANDOFF\n")
	for _, p := range live {
		handoff := answerNo
		if p.Handoff {
			handoff = answerYes
		}
		a.printf(tw, "%s\t%s\t%s\n", p.Label, peerState(p), handoff)
	}
	if err := tw.Flush(); err != nil {
		return a.fail(fmt.Errorf("write peers: %w", err))
	}
	return ExitOK
}

func peerState(p peers.Peer) string {
	switch {
	case p.Unavailable != "":
		return stateUnavailable
	case p.Away:
		return stateAway
	case p.IdleSince.IsZero():
		return stateBusy
	default:
		return stateIdle
	}
}

// ownRecord returns the record that holds the messaging socket of the caller.
func (a *app) ownRecord(live []peers.Peer) (peers.Peer, error) {
	socket := a.env.Getenv(messagingSocketEnv)
	i := slices.IndexFunc(live, func(p peers.Peer) bool { return p.Socket == socket })
	if i < 0 {
		return peers.Peer{}, errNoOwnRecord
	}
	return live[i], nil
}

// setAway changes the record of the calling session.
func (a *app) setAway(store *peers.Store, live []peers.Peer, away bool) error {
	self, err := a.ownRecord(live)
	if err != nil {
		return err
	}
	self.Away, self.UpdatedAt = away, a.env.Now()
	return store.Put(self)
}
