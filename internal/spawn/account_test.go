package spawn_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/spawn"
)

func TestPickAccount(t *testing.T) {
	const own, work, personal = "/h/.claude", "/h/.claude-work", "/h/.claude-personal"
	all := []string{own, work, personal}
	peer := func(account, failure string) peers.Peer { return peers.Peer{Account: account, Unavailable: failure} }
	tests := []struct {
		name    string
		want    string
		live    []peers.Peer
		pending []string
	}{
		{"first free that is not the caller's", work, []peers.Peer{peer(own, "")}, nil},
		{"skips a live account", personal, []peers.Peer{peer(own, ""), peer(work, "")}, nil},
		{"skips a pending spawn", personal, []peers.Peer{peer(own, "")}, []string{work}},
		{"another live account before the caller's", work, []peers.Peer{peer(own, ""), peer(work, ""), peer(personal, "")}, nil},
		{"never an unavailable account", personal, []peers.Peer{peer(own, ""), peer(work, "rate_limit")}, nil},
		{"caller's last", own, []peers.Peer{peer(own, ""), peer(work, "rate_limit"), peer(personal, "billing_error")}, nil},
		{"none", "", []peers.Peer{peer(own, "rate_limit"), peer(work, "rate_limit"), peer(personal, "rate_limit")}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := spawn.PickAccount(all, own, tt.live, tt.pending)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.want != "", ok)
		})
	}
}
