package leftover

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

// RatchetName is the Check.Name of the ratchet check.
const RatchetName = "ratchet"

const (
	ratchetRel   = "collab/ratchet"
	cacheName    = "cache"
	worktreeTmp  = "wt-"
	cacheTmp     = "tmp-"
	dirMode      = 0o700
	fileMode     = 0o600
	cacheKeySep  = "."
	newLineSplit = "\n"
)

var shaPattern = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

type ratchet struct {
	git gitx.Runner
	sh  cmdx.Runner
}

// Ratchet returns the check that rejects output lines the task adds to the ratchet commands.
func Ratchet(git gitx.Runner, sh cmdx.Runner) check.Check {
	return ratchet{git: git, sh: sh}
}

// Name implements check.Check.
func (ratchet) Name() string { return RatchetName }

// Run implements check.Check. Exit codes of the commands are ignored.
func (r ratchet) Run(ctx context.Context, in check.Input) (findings []check.Finding, err error) {
	if in.Config == nil || len(in.Config.Ratchet) == 0 {
		return nil, nil
	}
	if !shaPattern.MatchString(in.BaseTip) {
		return nil, fmt.Errorf("%s: base tip %q is not a commit id", RatchetName, in.BaseTip)
	}
	root := filepath.Join(in.CommonDir, filepath.FromSlash(ratchetRel))
	base := &baseTree{git: r.git, repoDir: in.Dir, root: root, sha: in.BaseTip, cleanupCtx: context.WithoutCancel(ctx)}
	defer func() {
		if cerr := base.close(); cerr != nil {
			err = errors.Join(err, cerr)
		}
	}()
	for _, command := range in.Config.Ratchet {
		baseOut, err := r.baseOutput(ctx, in, base, command)
		if err != nil {
			return nil, err
		}
		head, err := r.sh.Run(ctx, in.Dir, command)
		if err != nil {
			return nil, fmt.Errorf("%s: head: %w", RatchetName, err)
		}
		findings = append(findings, newLines(command, baseOut, head.Output)...)
	}
	return findings, nil
}

// baseOutput returns the cached output of command on the base tip, running it once per tip.
func (r ratchet) baseOutput(ctx context.Context, in check.Input, base *baseTree, command string) (string, error) {
	cache := filepath.Join(base.root, cacheName)
	sum := sha256.Sum256([]byte(command))
	file := filepath.Join(cache, in.BaseTip+cacheKeySep+hex.EncodeToString(sum[:]))
	// #nosec G304 -- the name is a validated commit id plus a hex digest under the git common dir.
	data, err := os.ReadFile(file)
	if err == nil {
		return string(data), nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%s: read cache: %w", RatchetName, err)
	}
	dir, err := base.dir(ctx)
	if err != nil {
		return "", err
	}
	res, err := r.sh.Run(ctx, dir, command)
	if err != nil {
		return "", fmt.Errorf("%s: base: %w", RatchetName, err)
	}
	if err := writeAtomic(cache, file, res.Output); err != nil {
		return "", err
	}
	return res.Output, nil
}

func writeAtomic(dir, file, content string) error {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("%s: cache dir: %w", RatchetName, err)
	}
	tmp, err := os.CreateTemp(dir, cacheTmp)
	if err != nil {
		return fmt.Errorf("%s: cache file: %w", RatchetName, err)
	}
	_, werr := tmp.WriteString(content)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		return errors.Join(fmt.Errorf("%s: write cache: %w", RatchetName, err), os.Remove(tmp.Name()))
	}
	if err := os.Chmod(tmp.Name(), fileMode); err != nil {
		return errors.Join(fmt.Errorf("%s: chmod cache: %w", RatchetName, err), os.Remove(tmp.Name()))
	}
	if err := os.Rename(tmp.Name(), file); err != nil {
		return errors.Join(fmt.Errorf("%s: publish cache: %w", RatchetName, err), os.Remove(tmp.Name()))
	}
	return nil
}

// newLines returns one finding per distinct line that occurs more often in head than in base.
func newLines(command, base, head string) []check.Finding {
	have := countLines(base)
	seen := map[string]int{}
	var findings []check.Finding
	for _, line := range lines(head) {
		seen[line]++
		if seen[line] == have[line]+1 {
			findings = append(findings, check.Finding{Check: RatchetName, Path: command, Detail: line})
		}
	}
	return findings
}

func lines(out string) []string {
	var kept []string
	for line := range strings.SplitSeq(out, newLineSplit) {
		if line = strings.TrimSpace(line); line != "" {
			kept = append(kept, line)
		}
	}
	return kept
}

func countLines(out string) map[string]int {
	counts := map[string]int{}
	for _, line := range lines(out) {
		counts[line]++
	}
	return counts
}

// baseTree is a throwaway detached worktree of the base tip, created on first use.
type baseTree struct {
	git        gitx.Runner
	cleanupCtx context.Context //nolint:containedctx // close runs after the caller context may be cancelled and must still clean up
	repoDir    string
	root       string
	sha        string
	path       string
}

func (b *baseTree) dir(ctx context.Context) (string, error) {
	if b.path != "" {
		return b.path, nil
	}
	if err := os.MkdirAll(b.root, dirMode); err != nil {
		return "", fmt.Errorf("%s: worktree root: %w", RatchetName, err)
	}
	path, err := os.MkdirTemp(b.root, worktreeTmp)
	if err != nil {
		return "", fmt.Errorf("%s: worktree dir: %w", RatchetName, err)
	}
	if _, err := b.git.Run(ctx, b.repoDir, "worktree", "add", "--detach", path, b.sha); err != nil {
		return "", errors.Join(fmt.Errorf("%s: add base worktree: %w", RatchetName, err), os.RemoveAll(path))
	}
	b.path = path
	return path, nil
}

func (b *baseTree) close() error {
	if b.path == "" {
		return nil
	}
	_, rmErr := b.git.Run(b.cleanupCtx, b.repoDir, "worktree", "remove", "--force", b.path)
	dirErr := os.RemoveAll(b.path)
	_, pruneErr := b.git.Run(b.cleanupCtx, b.repoDir, "worktree", "prune")
	b.path = ""
	if err := errors.Join(rmErr, dirErr, pruneErr); err != nil {
		return fmt.Errorf("%s: remove base worktree: %w", RatchetName, err)
	}
	return nil
}
