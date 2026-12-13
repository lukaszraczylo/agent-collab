package treelock

import "sync"

const MaxHoldAttempts = maxHoldAttempts

var hooks sync.Map

func init() {
	afterLock = func(lockPath string) {
		if fn, ok := hooks.Load(lockPath); ok {
			fn.(func())()
		}
	}
}

// OnAfterLock runs fn after each flock of the tree's lock file until the returned func runs.
func OnAfterLock(tree string, fn func()) (stop func()) {
	hooks.Store(tree+Suffix, fn)
	return func() { hooks.Delete(tree + Suffix) }
}
