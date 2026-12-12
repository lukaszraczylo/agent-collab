package queue

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	rejectedDir      = "rejected"
	rejectedLogName  = "gate.log"
	artifactsNote    = "\nartifacts kept in "
	artifactsFailure = "\nartifacts not kept: "
)

// clearRejected removes the artifacts that an earlier rejection of the task left behind.
func (l *lander) clearRejected(id string) error {
	dir, err := l.stateDir(rejectedDir, id)
	if err != nil {
		return err
	}
	return wrap("clear "+dir, os.RemoveAll(dir))
}

// keepArtifacts moves the configured paths that exist in the land tree into the task's rejected
// directory, before the tree is removed, and copies the gate log next to them. It returns
// the directory, or "" when nothing was kept.
func (l *lander) keepArtifacts(wt, id string, paths []string) (string, error) {
	if len(paths) == 0 {
		return "", nil
	}
	dest, err := l.stateDir(rejectedDir, id)
	if err != nil {
		return "", err
	}
	kept := false
	for _, rel := range paths {
		src := filepath.Join(wt, rel)
		if !within(wt, src) {
			return "", fmt.Errorf("artifact %s is outside the land tree", rel)
		}
		if _, err := os.Lstat(src); err != nil {
			continue
		}
		if err := moveTree(src, filepath.Join(dest, rel)); err != nil {
			return dest, fmt.Errorf("keep artifact %s: %w", rel, err)
		}
		kept = true
	}
	logSrc, err := l.gateLogPath(id)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(logSrc); err == nil {
		if err := os.MkdirAll(dest, dirMode); err != nil {
			return dest, fmt.Errorf("create %s: %w", dest, err)
		}
		if err := copyFile(logSrc, filepath.Join(dest, rejectedLogName), info.Mode().Perm()); err != nil {
			return dest, fmt.Errorf("copy gate log: %w", err)
		}
		kept = true
	}
	if !kept {
		return "", nil
	}
	return dest, nil
}

// attachArtifacts keeps the artifacts of a rejected task and names their directory in the
// verdict. A failure to keep them is reported in the detail; the rejection stands.
func (l *lander) attachArtifacts(wt string, t registry.Task, paths []string, v *verdict) {
	dest, err := l.keepArtifacts(wt, t.ID, paths)
	if err != nil {
		v.detail += artifactsFailure + err.Error()
		v.fields[FieldDetail] = v.detail
	}
	if dest == "" {
		return
	}
	v.detail += artifactsNote + dest
	v.fields[FieldArtifacts] = dest
}
