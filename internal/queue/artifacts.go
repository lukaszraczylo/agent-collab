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
	artifactsSkipped = "\nartifact skipped, it resolves outside the land tree: "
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
// the directory, or "" when nothing was kept, and the paths it skipped because a symlink in
// their parent directories leads out of the tree.
func (l *lander) keepArtifacts(wt, id string, paths []string) (dest string, skipped []string, err error) {
	if len(paths) == 0 {
		return "", nil, nil
	}
	dest, err = l.stateDir(rejectedDir, id)
	if err != nil {
		return "", nil, err
	}
	root, err := filepath.EvalSymlinks(wt)
	if err != nil {
		return "", nil, fmt.Errorf("resolve %s: %w", wt, err)
	}
	kept := false
	for _, rel := range paths {
		src := filepath.Join(wt, rel)
		if !within(wt, src) {
			return "", skipped, fmt.Errorf("artifact %s is outside the land tree", rel)
		}
		parent, err := filepath.EvalSymlinks(filepath.Dir(src))
		if err != nil {
			continue
		}
		if parent != root && !within(root, parent) {
			skipped = append(skipped, rel)
			continue
		}
		src = filepath.Join(parent, filepath.Base(src))
		if _, err := os.Lstat(src); err != nil {
			continue
		}
		if err := moveTree(src, filepath.Join(dest, rel)); err != nil {
			return dest, skipped, fmt.Errorf("keep artifact %s: %w", rel, err)
		}
		kept = true
	}
	logSrc, err := l.gateLogPath(id)
	if err != nil {
		return "", skipped, err
	}
	if info, err := os.Stat(logSrc); err == nil {
		if err := os.MkdirAll(dest, dirMode); err != nil {
			return dest, skipped, fmt.Errorf("create %s: %w", dest, err)
		}
		if err := copyFile(logSrc, filepath.Join(dest, rejectedLogName), info.Mode().Perm()); err != nil {
			return dest, skipped, fmt.Errorf("copy gate log: %w", err)
		}
		kept = true
	}
	if !kept {
		return "", skipped, nil
	}
	return dest, skipped, nil
}

// attachArtifacts keeps the artifacts of a rejected task and names their directory in the
// verdict. A failure to keep them is reported in the detail; the rejection stands.
func (l *lander) attachArtifacts(wt string, t registry.Task, paths []string, v *verdict) {
	dest, skipped, err := l.keepArtifacts(wt, t.ID, paths)
	for _, rel := range skipped {
		v.detail += artifactsSkipped + rel
		v.fields[FieldDetail] = v.detail
	}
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
