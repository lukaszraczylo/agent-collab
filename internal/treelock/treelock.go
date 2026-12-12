// Package treelock marks a throwaway worktree as in use by a running collab process.
//
// The lock is an flock on a file beside the tree, so it ends with the process that holds it,
// also after a crash. collab doctor uses it to tell a live tree from a leftover.
package treelock

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// Suffix names the lock file beside a tree: <tree> + Suffix.
const Suffix = ".lock"

const fileMode = 0o600

// ErrBusy means another live process holds the tree.
var ErrBusy = errors.New("tree is in use by another collab process")

// Hold locks the tree at path until release runs. It returns ErrBusy when another process holds it.
func Hold(path string) (release func() error, err error) {
	lockPath := path + Suffix
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, fileMode) // #nosec G304 -- path is a tree under the landing root
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", lockPath, err)
	}
	if err := flock(file, syscall.LOCK_EX); err != nil {
		closeErr := file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.Join(fmt.Errorf("lock %s: %w", lockPath, ErrBusy), closeErr)
		}
		return nil, errors.Join(fmt.Errorf("lock %s: %w", lockPath, err), closeErr)
	}
	return func() error {
		// Remove first: a new holder then locks a new file, never the one being closed.
		rmErr := os.Remove(lockPath)
		if errors.Is(rmErr, fs.ErrNotExist) {
			rmErr = nil
		}
		return errors.Join(rmErr, file.Close())
	}, nil
}

// Busy reports whether a live process holds the tree at path.
func Busy(path string) (bool, error) {
	lockPath := path + Suffix
	file, err := os.Open(lockPath) // #nosec G304 -- path is a tree under the landing root
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open %s: %w", lockPath, err)
	}
	lockErr := flock(file, syscall.LOCK_SH)
	closeErr := file.Close() // closing the descriptor drops a lock that this probe took
	if errors.Is(lockErr, syscall.EWOULDBLOCK) {
		return true, closeErr
	}
	if lockErr != nil {
		return false, errors.Join(fmt.Errorf("probe %s: %w", lockPath, lockErr), closeErr)
	}
	return false, closeErr
}

func flock(file *os.File, how int) error {
	for {
		err := syscall.Flock(int(file.Fd()), how|syscall.LOCK_NB) // #nosec G115 -- fd fits in int
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
