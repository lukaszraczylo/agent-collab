package hook

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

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
	pushdBuiltin    = "pushd"
	popdBuiltin     = "popd"
	flagDir         = "-C"
	flagConfig      = "-c"
	flagEnd         = "--"
	homeTilde       = "~"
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
			fmt.Sprintf(worktreeAdvice, "work in the path that it prints; a throwaway `git worktree add --detach` is allowed; "+
				"write a literal path in `cd` and `git -C`, because the guard stays on for a directory that it cannot read")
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
		// A cd that starts a group always runs when the group does, also after `||`.
		if at.enter(c) && c.words[0] == cdBuiltin {
			c.afterOr = false
		}
		vars.assign(c)
		words := commandWords(c.words)
		lead := c.words[:len(c.words)-len(words)]
		// A negated cd can go on after a failure, so the old directories stay, as after `||`.
		if slices.Contains(lead, "!") {
			c.afterOr = true
		}
		// Only cd, pushd and git leave the previous directory known: any other command may change it.
		if len(words) == 0 || !slices.Contains([]string{cdBuiltin, pushdBuiltin}, words[0]) && !isGit(words[0]) {
			at.prev = nil
		}
		if len(words) == 0 {
			at.made = at.made || mayCreateDirs(c.words)
			continue
		}
		// `command` and `exec` make zsh look for an external program, which cannot move the shell.
		external := slices.ContainsFunc(lead, func(w string) bool {
			return w == "command" || w == "exec"
		})
		plain := len(words) == len(c.words) && len(operands(words[1:])) == 1
		switch {
		case words[0] == cdBuiltin && len(words) > 1:
			args, checked := cdArgs(words[1:])
			switch {
			case !checked:
				at.cd(vars.expand(words[1]), plain, c)
			case len(args) > 0:
				at.tryCd(args, vars, external, len(words) == len(c.words) && len(args) == 1, c)
			default:
				at.prev = nil
			}
		case words[0] == cdBuiltin:
			at.prev = nil
		case words[0] == pushdBuiltin:
			if args := operands(words[1:]); isDirOperand(args) {
				at.pushed = at.union(at.pushed, at.dirs)
				at.tryCd(args, vars, external, plain, c)
			} else {
				at.pop()
			}
		case words[0] == popdBuiltin:
			at.pop()
		case isGit(words[0]):
			dirs = append(dirs, at.worktreeAdds(words[1:], vars)...)
		}
		at.made = at.made || mayCreateDirs(words)
	}
	return dirs
}

var redirection = regexp.MustCompile(`^[0-9]*>+\|?`)

// worktreeAdds returns each directory in which words, the arguments of git, can add a worktree.
func (l *location) worktreeAdds(words []string, vars shellVars) []string {
	// The empty entry reads `$OLDPWD` as a directory with that name.
	prev := append([]string{""}, l.prev...)
	if l.prev == nil {
		prev = l.union([]string{"", l.start}, l.left)
	}
	var out []string
	for _, dir := range l.dirs {
		for _, p := range prev {
			if d, ok := worktreeAddDir(words, dir, p, vars); ok && !slices.Contains(out, d) {
				out = append(out, d)
			}
		}
	}
	return out
}

// maxDirs bounds the directories that uncertain cd commands can add up to.
const maxDirs = 16

// shellDirs is where the shell can be at one point of a command line.
type shellDirs struct {
	dirs []string
	// stayed holds where the shell is when a cd of the current `&&` chain did not run.
	stayed []string
	// pushed holds every directory that a pushd left.
	pushed []string
	// prev holds the previous directory; nil when the command line does not show it.
	prev []string
	// left holds the directories that a cd to the previous directory dropped since the last other cd.
	// An unsure previous directory can still be one of them.
	left []string
}

// location follows the directory through a command line, one command at a time.
type location struct {
	// guarded caches mayGuard, which reads the file system.
	guarded map[string]bool
	shellDirs
	// start is the directory the command line starts in.
	start string
	// outer holds the directories to go back to when each open group ends.
	outer  []shellDirs
	groups []int
	// made is true after a command that can create a directory, which the hook then cannot see yet.
	made bool
}

func newLocation(cwd string) *location {
	return &location{start: cwd, guarded: map[string]bool{}, shellDirs: shellDirs{dirs: []string{cwd}}}
}

// enter leaves and opens the groups of c and ends the `&&` chain that c does not continue.
// It reports whether c is the first command of a group.
func (l *location) enter(c shellCommand) bool {
	same := 0
	for same < len(l.groups) && same < len(c.groups) && l.groups[same] == c.groups[same] {
		same++
	}
	if same < len(l.groups) {
		l.shellDirs = l.outer[same]
		l.outer, l.groups = l.outer[:same], l.groups[:same]
	}
	if !c.chained {
		// A cd that did not run leaves another previous directory.
		if len(l.stayed) > 0 {
			l.prev = nil
		}
		l.dirs, l.stayed = l.union(l.stayed, l.dirs), nil
	}
	for _, id := range c.groups[same:] {
		l.outer, l.groups = append(l.outer, l.shellDirs), append(l.groups, id)
	}
	return same < len(c.groups)
}

// cd moves to target. A cd that may not run keeps the old directories, so the guard stays on there.
// plain is true when the command is a cd with this one operand and nothing before it.
func (l *location) cd(target string, plain bool, c shellCommand) {
	previous := isPreviousDir(target)
	known := !previous || (plain && l.prev != nil)
	var moved []string
	switch {
	case !previous:
		for _, dir := range l.dirs {
			moved = append(moved, joinDir(dir, target))
		}
	case known:
		_, rest, _ := strings.Cut(target, "/")
		for _, dir := range l.prev {
			moved = append(moved, joinDir(dir, rest))
		}
	default:
		// The command line does not show the previous directory, so it resolves below the start.
		moved = []string{joinDir(l.start, target)}
	}
	succeeds := plain && known && !c.afterOr
	for _, dir := range l.dirs {
		if previous {
			succeeds = succeeds && !slices.ContainsFunc(moved, func(m string) bool { return !isDir(dir, m) })
		} else {
			succeeds = succeeds && isDir(dir, target)
		}
	}
	// A cd to a missing directory leaves the shell where it is, unless `&&` skips what follows.
	missing := !previous && !l.made && isLiteral(target) &&
		slices.ContainsFunc(l.dirs, func(dir string) bool { return !isDir(dir, target) })
	old := l.dirs
	l.prev = nil
	// A directory that does not exist means that an earlier cd failed.
	if succeeds && !slices.ContainsFunc(old, func(dir string) bool { return !isDir(dir, ".") }) {
		l.prev = old
	}
	switch {
	case !previous:
		l.left = nil
	case succeeds:
		l.left = l.union(l.left, old)
	default:
		moved = l.union(moved, l.left)
	}
	switch {
	// An unsure previous directory can be any earlier one, so the current directories stay too.
	case c.afterOr || (previous && !succeeds):
		l.dirs = l.union(l.dirs, moved)
		return
	case !c.runs || missing:
		l.stayed = l.union(l.stayed, l.dirs)
	}
	l.dirs = l.union(nil, moved)
}

// mayCreateDirs is false for cd, pushd and for words that run no program.
func mayCreateDirs(words []string) bool {
	if len(words) > 0 && (words[0] == cdBuiltin || words[0] == pushdBuiltin) {
		return false
	}
	// A quoted substitution in an assignment runs a program that the lexer does not split off.
	return slices.ContainsFunc(words, func(w string) bool {
		return !isAssignment(w) || strings.Contains(w, "$(") || strings.ContainsRune(w, backquote)
	})
}

// isLiteral reports a target that the shell does not rewrite, apart from a leading `~/`.
func isLiteral(target string) bool {
	return !strings.ContainsAny(target, "$`*?[{") && (!strings.HasPrefix(target, homeTilde) || target == homeTilde ||
		strings.HasPrefix(target, homeTilde+"/"))
}

// isPreviousDir reports a target that names the directory the shell was in before.
func isPreviousDir(target string) bool {
	first, _, _ := strings.Cut(target, "/")
	return slices.Contains([]string{"-", "~-", "$OLDPWD", "${OLDPWD}"}, first)
}

// pop handles popd and the stack rotations. It does not track the stack order, so the shell
// can then be in any directory that a pushd left.
func (l *location) pop() { l.dirs, l.prev = l.union(l.dirs, l.pushed), nil }

// tryCd moves to the first of args. It also keeps each directory from which the shell can reject the move:
// more than one operand, an external cd, or a target that is not a directory.
func (l *location) tryCd(args []string, vars shellVars, external, plain bool, c shellCommand) {
	target := vars.expand(args[0])
	var kept []string
	for _, dir := range l.dirs {
		// cd checks a previous directory itself.
		if external || len(args) > 1 || (!isPreviousDir(target) && !isDir(dir, target)) {
			kept = append(kept, dir)
		}
	}
	l.cd(target, plain && !external, c)
	l.dirs = l.union(kept, l.dirs)
}

// isDir does not clean the path first: the shell rejects `missing/..` and `file/..`.
func isDir(dir, target string) bool {
	path := target
	switch {
	case target == homeTilde || strings.HasPrefix(target, homeTilde+"/"):
		path = joinDir(dir, target)
	case !filepath.IsAbs(target):
		path = dir + string(filepath.Separator) + target
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// cdArgs returns the operands of a cd with `--`, -L, -P or a bare tilde. checked is false for every
// other form: its first argument is the target as written.
func cdArgs(args []string) (rest []string, checked bool) {
	isOption := func(arg string) bool {
		return len(arg) > 1 && arg[0] == '-' && strings.Trim(arg[1:], "LP") == ""
	}
	if !isOption(args[0]) && args[0] != flagEnd && args[0] != homeTilde {
		return nil, false
	}
	for len(args) > 0 && isOption(args[0]) {
		args = args[1:]
	}
	return operands(args), true
}

// operands drops a leading `--` and the output redirections.
func operands(args []string) []string {
	if len(args) > 0 && args[0] == flagEnd {
		args = args[1:]
	}
	var out []string
	for i := 0; i < len(args); i++ {
		op := redirection.FindString(args[i])
		switch op {
		case "":
			out = append(out, args[i])
		case args[i]: // the file is the next word
			i++
		}
	}
	return out
}

// isDirOperand is false for a pushd that swaps or rotates the stack, or only edits it.
// `pushd -` goes to the previous directory.
func isDirOperand(args []string) bool {
	return len(args) > 0 && (args[0] == "-" || !strings.HasPrefix(args[0], "+") && !strings.HasPrefix(args[0], "-"))
}

// union returns the directories of a, then the new ones of b, at most maxDirs of them.
// Over that number it keeps the directories where the guard is on, then the newer ones of b.
func (l *location) union(a, b []string) []string {
	out := slices.Clone(a)
	for _, dir := range b {
		if !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	if len(out) <= maxDirs {
		return out
	}
	rank := func(dir string) int {
		switch {
		case l.mayGuard(dir):
			return 0
		case slices.Contains(b, dir):
			return 1
		default:
			return 2
		}
	}
	slices.SortStableFunc(out, func(x, y string) int { return rank(x) - rank(y) })
	return out[:maxDirs]
}

// mayGuard reports a directory that CheckWorktree can deny. It uses resolvePath only for a dangling
// link, because resolvePath lists directories to find the stored case of each name.
func (l *location) mayGuard(dir string) bool {
	if guarded, ok := l.guarded[dir]; ok {
		return guarded
	}
	guarded := true
	_, err := os.Stat(dir)
	switch {
	// A directory that is not there is in the checkout of its parent.
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ENAMETOOLONG):
		// A dangling link is in the checkout of its target, not of its parent.
		if info, linkErr := os.Lstat(dir); linkErr == nil && info.Mode()&fs.ModeSymlink != 0 {
			if target, resolveErr := resolvePath(dir); resolveErr == nil {
				guarded = l.mayGuard(target)
			}
			break
		}
		parent := filepath.Dir(dir)
		guarded = parent != dir && l.mayGuard(parent)
	case err == nil:
		if resolved, linkErr := filepath.EvalSymlinks(dir); linkErr == nil {
			top, found := findCheckout(resolved)
			guarded = found && fileExists(filepath.Join(top, config.FileName))
		}
	}
	l.guarded[dir] = guarded
	return guarded
}

// commandWords drops the shell keywords and variable assignments that can stand before a program name.
// After a wrapper program such as env or nohup, the command starts at the first git word. After find,
// it starts at the git word of the first -exec that runs git.
func commandWords(words []string) []string {
	words = dropLead(words)
	if len(words) == 0 {
		return words
	}
	wrappers := []string{
		"env", "nice", "nohup", "sudo", "timeout", "gtimeout", "xargs",
		"setsid", "stdbuf", "ionice", "caffeinate",
	}
	switch name := filepath.Base(words[0]); {
	case slices.Contains(wrappers, name):
		if i := slices.IndexFunc(words, isGit); i > 0 {
			return words[i:]
		}
	case name == "find":
		actions := []string{"-exec", "-execdir", "-ok", "-okdir"}
		for i := 1; i+1 < len(words); i++ {
			if slices.Contains(actions, words[i]) && isGit(words[i+1]) {
				return words[i+1:]
			}
		}
	}
	return words
}

func dropLead(words []string) []string {
	lead := []string{"{", "!", "if", "elif", "while", "until", "then", "do", "else", "time", "command", "exec"}
	for len(words) > 0 {
		switch first := words[0]; {
		case first == "coproc":
			// `coproc NAME` takes a name only before a compound command.
			if len(words) > 2 && slices.Contains(compoundWords, words[2]) {
				words = words[1:]
			}
		// `builtin` runs only builtins, so it leads to `command` and `exec`, never to a program.
		case first == "builtin" && len(words) > 1 && (words[1] == "command" || words[1] == "exec"):
		case (first == "time" || first == "command") && len(words) > 1 && words[1] == "-p":
			words = words[1:]
		case !slices.Contains(lead, first) && !isAssignment(first):
			return words
		}
		words = words[1:]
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

// worktreeAddDir reads the words after `git`. prev is the previous directory of the shell, or empty.
// ok is true for `worktree add` without a detach or help flag.
func worktreeAddDir(words []string, dir, prev string, vars shellVars) (string, bool) {
	valued := []string{"--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env", flagConfig}
	i := 0
	for i < len(words) && strings.HasPrefix(words[i], "-") {
		switch {
		case words[i] == flagDir && i+1 < len(words):
			next := vars.expand(words[i+1])
			// git reads `-` as a directory name, not as the previous directory.
			if first, rest, _ := strings.Cut(next, "/"); prev != "" && first != "-" && isPreviousDir(next) {
				dir = joinDir(prev, rest)
			} else {
				dir = joinDir(dir, next)
			}
			i++
		case slices.Contains(valued, words[i]):
			i++
		}
		i++
	}
	if i+1 >= len(words) || words[i] != worktreeWord || words[i+1] != worktreeAddWord {
		return "", false
	}
	if !addsBranchTree(words[i+2:]) {
		return "", false
	}
	return dir, true
}

// addsBranchTree reads the arguments of `worktree add`. It is false when they detach or ask for help.
// As in git, the last detach flag wins and a long flag can be shortened.
func addsBranchTree(args []string) bool {
	detached := false
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == flagEnd:
			return !detached
		case arg == "--help":
			return false
		case isLongFlag(arg, "--", "detach"):
			detached = true
		case isLongFlag(arg, "--no-", "detach"):
			detached = false
		// Only the value as a separate argument is skipped; `--reason=x` holds it.
		case isLongFlag(arg, "--", "reason"):
			i++
		case strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--"):
			// -b and -B take the rest of the group, or the next argument, as their value.
			rest := strings.TrimLeft(arg[1:], "fq")
			if strings.HasPrefix(rest, "d") {
				detached = true
				rest = strings.TrimLeft(rest, "dfq")
			}
			switch {
			case strings.HasPrefix(rest, "h"):
				return false
			case rest == "b" || rest == "B":
				i++
			}
		}
	}
	return !detached
}

// isLongFlag reports arg as prefix plus name, or plus the start of name.
func isLongFlag(arg, prefix, name string) bool {
	rest, ok := strings.CutPrefix(arg, prefix)
	return ok && rest != "" && strings.HasPrefix(name, rest)
}

func joinDir(dir, next string) string {
	if rest, ok := strings.CutPrefix(next, homeTilde); ok && (rest == "" || rest[0] == '/') {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	if filepath.IsAbs(next) {
		return filepath.Clean(next)
	}
	return filepath.Join(dir, next)
}
