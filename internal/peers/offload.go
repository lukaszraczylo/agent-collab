package peers

import (
	"slices"

	"github.com/lukaszraczylo/agent-collab/internal/offload"
)

// Visible returns the peers that self can see and offload to. A session whose account list
// excludes sees none, and nobody sees an excluded account.
func Visible(self Peer, others []Peer, list offload.List) []Peer {
	if !list.Allows(self.Account) {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(others), func(p Peer) bool { return !list.Allows(p.Account) })
}
