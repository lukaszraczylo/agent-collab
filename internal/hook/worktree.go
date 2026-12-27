package hook

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// WorktreeSource names the way a worktree would be created outside collab.
type WorktreeSource int

// The ways that the editor hook knows.
const (
	// SourceAgent is a subagent call with worktree isolation.
	SourceAgent WorktreeSource = iota + 1
	// SourceEnter is the EnterWorktree tool creating a worktree.
	SourceEnter
	// SourceGit is `git worktree add` that does not detach.
	SourceGit
)

const (
	worktreeWord    = "worktree"
	worktreeAddWord = "add"
	gitProgram      = "git"
	cdBuiltin       = "cd"
	flagDir         = "-C"
	flagConfig      = "-c"
	flagEnd         = "--"
	homePrefix      = "~/"
	worktreeAdvice  = "this repository uses collab; run `collab start <id> --scope <prefix>` and %s"
)

func (s WorktreeSource) denial() string {
	switch s {
	case SourceAgent:
		return "agent with `isolation: \"worktree\"` denied: " +
			fmt.Sprintf(worktreeAdvice, "dispatch the agent, without `isolation`, into the path that it prints")
	case SourceEnter:
		return "EnterWorktree denied: " +
			fmt.Sprintf(worktreeAdvice, "enter the path that it prints")
	default:
		return "`git worktree add` denied: " +
			fmt.Sprintf(worktreeAdvice, "work in the path that it prints; a throwaway `git worktree add --detach` is allowed")
	}
}

// CheckWorktree decides whether a worktree may be created outside collab from dir.
// It denies in a checkout whose base branch, or checked-out branch when no task is live, holds .collab.yaml.
// It starts no git process unless the checkout has a .collab.yaml file.
func CheckWorktree(ctx context.Context, git gitx.Runner, open Opener, dir string, src WorktreeSource) (Decision, error) {
	on, err := enabled(ctx, git, open, dir)
	if be, ok := asBroken(err); ok {
		return be.decide("worktree creation"), nil
	}
	if err != nil || !on {
		return allow(), err
	}
	return deny(src.denial()), nil
}

func enabled(ctx context.Context, git gitx.Runner, open Opener, dir string) (bool, error) {
	resolved, err := resolvePath(dir)
	if err != nil {
		return false, err
	}
	candidate, found := findCheckout(resolved)
	if !found || !fileExists(filepath.Join(candidate, config.FileName)) {
		return false, nil
	}
	repo, err := gitx.Discover(ctx, git, candidate)
	if errors.Is(err, gitx.ErrNotRepo) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("discover %s: %w", candidate, err)
	}
	if repo.Top == "" {
		return false, nil
	}
	tasks, err := open(repo.CommonDir).List()
	if err != nil {
		return false, fmt.Errorf("list tasks: %w", err)
	}
	base := registry.PinnedBase(tasks)
	if base == "" {
		base = repo.Branch
	}
	if base == "" {
		return false, nil
	}
	_, err = config.LoadRef(ctx, git, repo.Top, branchPrefix+base)
	if errors.Is(err, config.ErrNotEnabled) {
		return false, nil
	}
	if err != nil {
		return false, loadError(repo.Top, base, err)
	}
	return true, nil
}

// WorktreeAddDirs returns the directory of each `git worktree add` in a shell command that does not detach.
// cwd is the directory the command starts in. Quoted text and heredoc bodies are not commands.
// A directory variable expands only when the command shows its value; else it stays as written,
// which resolves below the current directory and keeps the guard on.
func WorktreeAddDirs(command, cwd string) []string {
	var dirs []string
	at := newLocation(cwd)
	commands := shellCommands(command)
	vars := shellVars{values: literalVars(commands), set: map[string]bool{}, seen: map[string]bool{}}
	for _, c := range commands {
		at.enter(c)
		vars.assign(c)
		words := commandWords(c.words)
		if len(words) == 0 {
			continue
		}
		switch {
		case words[0] == cdBuiltin:
			if len(words) > 1 {
				at.cd(vars.expand(words[1]), c.runs)
			}
		case isGit(words[0]):
			for _, dir := range at.dirs {
				if d, ok := worktreeAddDir(words[1:], dir, vars); ok {
					dirs = append(dirs, d)
				}
			}
		}
	}
	return dirs
}

// maxDirs bounds the directories that uncertain cd commands can add up to.
const maxDirs = 16

// shellDirs is where the shell can be at one point of a command line.
type shellDirs struct {
	dirs []string
	// stayed holds where the shell is when a cd of the current `&&` chain did not run.
	stayed []string
}

// location follows the directory through a command line, one command at a time.
type location struct {
	shellDirs
	// outer holds the directories to go back to when each open group ends.
	outer  []shellDirs
	groups []int
}

func newLocation(cwd string) *location {
	return &location{shellDirs: shellDirs{dirs: []string{cwd}}}
}

// enter leaves and opens the groups of c and ends the `&&` chain that c does not continue.
func (l *location) enter(c shellCommand) {
	same := 0
	for same < len(l.groups) && same < len(c.groups) && l.groups[same] == c.groups[same] {
		same++
	}
	if same < len(l.groups) {
		l.shellDirs = l.outer[same]
		l.outer, l.groups = l.outer[:same], l.groups[:same]
	}
	if !c.chained {
		l.dirs, l.stayed = union(l.stayed, l.dirs), nil
	}
	for _, id := range c.groups[same:] {
		l.outer, l.groups = append(l.outer, l.shellDirs), append(l.groups, id)
	}
}

// cd moves to target. A cd that may not run keeps the old directories, so the guard stays on there.
func (l *location) cd(target string, runs bool) {
	moved := make([]string, len(l.dirs))
	for i, dir := range l.dirs {
		moved[i] = joinDir(dir, target)
	}
	if !runs {
		l.stayed = union(l.stayed, l.dirs)
	}
	l.dirs = union(nil, moved)
}

// union returns the directories of a, then the new ones of b, at most maxDirs of them.
func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, dir := range b {
		if len(out) < maxDirs && !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	return out
}

// commandWords drops the shell keywords and variable assignments that can stand before a program name.
// After a wrapper program such as env or nohup, the command starts at the first git word.
func commandWords(words []string) []string {
	lead := []string{"{", "!", "if", "elif", "while", "until", "then", "do", "else", "time", "command", "exec"}
	for len(words) > 0 && (slices.Contains(lead, words[0]) || isAssignment(words[0])) {
		words = words[1:]
	}
	wrappers := []string{"env", "nice", "nohup", "sudo", "timeout", "gtimeout", "xargs"}
	if len(words) > 0 && slices.Contains(wrappers, filepath.Base(words[0])) {
		if i := slices.IndexFunc(words, isGit); i > 0 {
			return words[i:]
		}
	}
	return words
}

func isGit(word string) bool { return filepath.Base(word) == gitProgram }

func isAssignment(word string) bool {
	name, _, ok := strings.Cut(word, "=")
	name = strings.TrimSuffix(name, "+")
	if !ok || name == "" {
		return false
	}
	for i, r := range name {
		letter := r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		if !letter && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// worktreeAddDir reads the words after `git`. ok is true for `worktree add` without a detach flag.
func worktreeAddDir(words []string, dir string, vars shellVars) (string, bool) {
	valued := []string{"--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env", flagConfig}
	i := 0
	for i < len(words) && strings.HasPrefix(words[i], "-") {
		switch {
		case words[i] == flagDir && i+1 < len(words):
			dir = joinDir(dir, vars.expand(words[i+1]))
			i++
		case slices.Contains(valued, words[i]):
			i++
		}
		i++
	}
	if i+1 >= len(words) || words[i] != worktreeWord || words[i+1] != worktreeAddWord {
		return "", false
	}
	for _, arg := range words[i+2:] {
		if arg == flagEnd {
			break
		}
		if arg == "--detach" || arg == "-d" {
			return "", false
		}
	}
	return dir, true
}

func joinDir(dir, next string) string {
	if strings.HasPrefix(next, homePrefix) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, next[len(homePrefix):])
		}
	}
	if filepath.IsAbs(next) {
		return filepath.Clean(next)
	}
	return filepath.Join(dir, next)
}
