package testrepo

import (
	"context"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// LockPatience bounds the wait for a released lock that a forking test still holds: a child
// shares the descriptor, and so the flock, from fork until exec.
const LockPatience = 2 * time.Second

// Patient is a registry whose LandLock without wait still waits for LockPatience.
type Patient struct{ *registry.FS }

// LandLock implements registry.Registry.
func (p Patient) LandLock(ctx context.Context, wait bool) (func() error, error) {
	if !wait {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, LockPatience)
		defer cancel()
	}
	return p.FS.LandLock(ctx, true)
}
