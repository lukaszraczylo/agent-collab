package spawn

import (
	"slices"

	"github.com/lukaszraczylo/agent-collab/internal/peers"
)

// PickAccount chooses the account of a new session from accounts, in their order: one without a
// live or pending session, else another than the caller's, else the caller's. It never picks an
// account that has an unavailable session.
func PickAccount(accounts []string, caller string, live []peers.Peer, pending []string) (string, bool) {
	used := slices.Clone(pending)
	var down []string
	for _, p := range live {
		used = append(used, p.Account)
		if p.Unavailable != "" {
			down = append(down, p.Account)
		}
	}
	best, bestRank := "", 0
	for _, a := range accounts {
		rank := 3
		switch {
		case slices.Contains(down, a):
			continue
		case a == caller:
			rank = 1
		case slices.Contains(used, a):
			rank = 2
		}
		if rank > bestRank {
			best, bestRank = a, rank
		}
	}
	return best, best != ""
}
