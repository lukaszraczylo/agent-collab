package leftover

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/treelock"
)

// RatchetName is the Check.Name of the ratchet check.
const RatchetName = "ratchet"

const (
	ratchetRel   = "collab/ratchet"
	cacheName    = "cache"
	worktreeTmp  = "_ratchet-"
	shortSHALen  = 12
	treeNameSep  = "-"
	cacheTmp     = "tmp-"
	dirMode      = 0o700
	fileMode     = 0o600
	cacheKeySep  = "."
	newLineSplit = "\n"

	// Shell exit statuses for a command that did not run.
	exitNotExecutable = 126
	exitNotFound      = 127

	rootPlaceholder = "$WORKTREE" // stands for the worktree root in compared output
	cacheMaxAge     = 7 * 24 * time.Hour
)

var errIncomplete = errors.New("command was interrupted")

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
	base := &baseTree{git: r.git, repoDir: in.Dir, commonDir: in.CommonDir, root: root, sha: in.BaseTip, cleanupCtx: context.WithoutCancel(ctx)}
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
		head, err := r.run(ctx, in.Dir, command, in.Config.GateTimeout)
		if err != nil {
			return nil, fmt.Errorf("%s: head run: %w", RatchetName, err)
		}
		findings = append(findings, newLines(command, baseOut, normalise(head.Output, in.Dir))...)
	}
	return findings, nil
}

// run runs one command, for at most limit when that is set.
func (r ratchet) run(ctx context.Context, dir, command string, limit time.Duration) (cmdx.Result, error) {
	cctx := ctx
	if limit > 0 {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	res, err := r.sh.Run(cctx, dir, command)
	if ctx.Err() == nil && errors.Is(cctx.Err(), context.DeadlineExceeded) {
		return res, fmt.Errorf("%q timed out after %s", command, limit)
	}
	return res, err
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
	res, err := r.run(ctx, dir, command, in.Config.GateTimeout)
	if err != nil {
		return "", fmt.Errorf("%s: base run: %w", RatchetName, err)
	}
	if ctxErr := ctx.Err(); ctxErr != nil || res.Code < 0 {
		return "", fmt.Errorf("%s: base run of %q did not complete: %w", RatchetName, command, errors.Join(ctxErr, errIncomplete))
	}
	if res.Code == exitNotExecutable || res.Code == exitNotFound {
		return "", fmt.Errorf("%s: base run of %q could not run (exit %d): %s", RatchetName, command, res.Code, strings.TrimSpace(res.Output))
	}
	out := normalise(res.Output, dir)
	// A silent failure can be a command that could not run, so it is not cached. It is not an
	// error either: grep exits non-zero when it finds nothing.
	if res.Code != 0 && res.Output == "" {
		return out, nil
	}
	if err := writeAtomic(cache, file, out); err != nil {
		return "", err
	}
	pruneCache(cache, in.BaseTip)
	return out, nil
}

// pruneCache removes cache files of other base tips that are older than cacheMaxAge. Errors are ignored on purpose.
func pruneCache(dir, keepTip string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-cacheMaxAge)
	for _, e := range entries {
		if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), keepTip+cacheKeySep) {
			continue
		}
		if info, err := e.Info(); err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, e.Name())) // a stale entry only costs disk, so a failed removal is not an error
	}
}

// normalise replaces each given root, and its symlink-resolved form, with one placeholder.
func normalise(out string, roots ...string) string {
	var forms []string
	add := func(p string) {
		if p = strings.TrimRight(p, string(filepath.Separator)); p != "" && !slices.Contains(forms, p) {
			forms = append(forms, p)
		}
	}
	for _, root := range roots {
		add(root)
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			add(resolved)
		}
	}
	if len(forms) == 0 {
		return out
	}
	slices.SortFunc(forms, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	pairs := make([]string, 0, 2*len(forms))
	for _, form := range forms {
		pairs = append(pairs, form, rootPlaceholder)
	}
	return strings.NewReplacer(pairs...).Replace(out)
}

// position matches the line and column that tools print after a file name, with or without an
// extension (Makefile:12). Lean: Collab.Ratchet.newLines_count needs keys without positions.
var position = regexp.MustCompile(`([^\s:]+):\d+(?::\d+)?`)

// dropPositions removes line and column numbers, because an edit above a finding moves it.
func dropPositions(out string) string {
	return position.ReplaceAllString(out, "$1")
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
// Lines are compared without their positions; the finding keeps the head line as printed.
func newLines(command, base, head string) []check.Finding {
	have := countLines(base)
	seen := map[string]int{}
	var findings []check.Finding
	for _, line := range lines(head) {
		key := dropPositions(line)
		seen[key]++
		if seen[key] == have[key]+1 {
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
		counts[dropPositions(line)]++
	}
	return counts
}

// baseTree is a throwaway detached worktree of the base tip, created on first use.
type baseTree struct {
	git        gitx.Runner
	cleanupCtx context.Context //nolint:containedctx // close runs after the caller context may be cancelled and must still clean up
	// release drops the tree lock that marks path as in use.
	release   func() error
	repoDir   string
	commonDir string
	root      string
	sha       string
	path      string
}

func (b *baseTree) dir(ctx context.Context) (string, error) {
	if b.path != "" {
		return b.path, nil
	}
	// The tree lives under the landing root, not the git dir: tools refuse a path with a .git segment.
	treeRoot, err := queue.EnsureLandRoot(ctx, b.git, b.commonDir)
	if err != nil {
		return "", fmt.Errorf("%s: worktree root: %w", RatchetName, err)
	}
	path, err := os.MkdirTemp(treeRoot, worktreeTmp+b.sha[:shortSHALen]+treeNameSep)
	if err != nil {
		return "", fmt.Errorf("%s: worktree dir: %w", RatchetName, err)
	}
	release, err := treelock.Hold(path)
	if err != nil {
		return "", errors.Join(fmt.Errorf("%s: claim base worktree: %w", RatchetName, err), os.RemoveAll(path))
	}
	if _, err := b.git.Run(ctx, b.repoDir, "worktree", "add", "--detach", path, b.sha); err != nil {
		return "", errors.Join(fmt.Errorf("%s: add base worktree: %w", RatchetName, err), os.RemoveAll(path), release())
	}
	b.path, b.release = path, release
	return path, nil
}

func (b *baseTree) close() error {
	if b.path == "" {
		return nil
	}
	_, rmErr := b.git.Run(b.cleanupCtx, b.repoDir, "worktree", "remove", "--force", b.path)
	dirErr := os.RemoveAll(b.path)
	_, pruneErr := b.git.Run(b.cleanupCtx, b.repoDir, "worktree", "prune")
	releaseErr := b.release()
	b.path, b.release = "", nil
	if err := errors.Join(rmErr, dirErr, pruneErr, releaseErr); err != nil {
		return fmt.Errorf("%s: remove base worktree: %w", RatchetName, err)
	}
	return nil
}
