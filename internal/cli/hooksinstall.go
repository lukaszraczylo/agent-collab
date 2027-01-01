package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/lukaszraczylo/agent-collab/examples/hooks"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

const (
	gitHookMode = 0o755
	execBits    = 0o111

	hooksPathKey = "core.hooksPath"
	noteHooks    = "collab: note: "
)

// gitHook is one git hook that collab installs.
type gitHook struct {
	name string
	// marker is the text that shows that a hook calls collab already.
	marker string
	// chain is what to add to a hook of another tool.
	chain string
}

func gitHooks() []gitHook {
	const guard = "if command -v collab >/dev/null 2>&1; then\n  collab %s || exit $?\nfi"
	return []gitHook{
		{name: "pre-commit", marker: "collab check-commit", chain: fmt.Sprintf(guard, "check-commit")},
		{name: "pre-merge-commit", marker: "collab check-commit", chain: fmt.Sprintf(guard, "check-commit --merge")},
		{name: "post-commit", marker: "collab radar", chain: "command -v collab >/dev/null 2>&1 && collab radar --quiet || true"},
	}
}

func (a *app) hooksCmd(ctx context.Context, args []string) int {
	flags := a.newFlags("hooks")
	local := flags.Bool("local", false, "write .claude/settings.local.json of the main checkout")
	git := flags.Bool("git", false, "install the git hooks instead of the Claude Code hooks")
	global := flags.Bool("global", false, "with --git: install for every repository")
	force := flags.Bool("force", false, "with --git: replace the hooks of another tool")
	dryRun := flags.Bool("dry-run", false, "print the changes and make none")
	pos, code, ok := parse(flags, args)
	if !ok {
		return code
	}
	switch {
	case len(pos) != 1 || pos[0] != subInstall:
		return a.usageError("usage: collab hooks %s", commandDocs()["hooks"].synopsis)
	case *git && *local:
		return a.usageError("--local is for the Claude Code hooks, not for --git")
	case !*git && (*global || *force):
		return a.usageError("--global and --force need --git")
	}
	var err error
	switch {
	case !*git:
		err = a.installClaudeHooks(ctx, *local, *dryRun)
	case *global:
		err = a.installGlobalGitHooks(ctx, *force, *dryRun)
	default:
		err = a.installRepoGitHooks(ctx, *force, *dryRun)
	}
	if err != nil {
		return a.fail(err)
	}
	return ExitOK
}

func (a *app) installClaudeHooks(ctx context.Context, local, dryRun bool) error {
	path, err := a.accountSettingsPath()
	if local {
		path, err = a.localSettingsPath(ctx)
	}
	if err != nil {
		return err
	}
	f, err := readSettingsFile(path)
	if err != nil {
		return err
	}
	changes, err := mergeHooks(f.keys)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	switch {
	case len(changes) == 0:
		a.printf(a.env.Stdout, "unchanged %s\n", path)
		return nil
	case dryRun:
		a.printf(a.env.Stdout, "would update %s\n  %s\n", path, strings.Join(changes, "\n  "))
		return nil
	}
	if err := f.write(); err != nil {
		return err
	}
	a.printf(a.env.Stdout, "%s\n", path)
	return nil
}

func (a *app) installRepoGitHooks(ctx context.Context, force, dryRun bool) error {
	repo, err := gitx.Discover(ctx, a.env.Git, a.env.Dir)
	if err != nil {
		return fmt.Errorf("locate repository: %w", err)
	}
	// git resolves a relative core.hooksPath from where it runs the hooks.
	from := repo.Top
	switch {
	case from != "":
	case repo.Bare:
		from = repo.CommonDir
	default:
		from = filepath.Dir(repo.CommonDir)
	}
	dir, err := a.env.Git.Run(ctx, from, "rev-parse", "--path-format=absolute", "--git-path", "hooks")
	if err != nil {
		return fmt.Errorf("locate the hooks directory: %w", err)
	}
	scope, err := a.env.Git.Run(ctx, from, "config", "--show-scope", "--get", hooksPathKey)
	if err != nil && gitx.ExitCode(err) != 1 {
		return fmt.Errorf("read %s: %w", hooksPathKey, err)
	}
	if name, _, _ := strings.Cut(scope, "\t"); name == "global" || name == "system" {
		a.printf(a.env.Stderr, noteHooks+"%s comes from the %s config, so %s serves every repository that uses it\n",
			hooksPathKey, name, dir)
	}
	return a.writeGitHooks(dir, force, dryRun)
}

// installGlobalGitHooks installs into the global core.hooksPath, and sets it only when it is unset.
func (a *app) installGlobalGitHooks(ctx context.Context, force, dryRun bool) error {
	dir, err := a.env.Git.Run(ctx, a.env.Dir, "config", "--global", "--includes", "--path", "--get", hooksPathKey)
	set := err == nil
	switch {
	case set && !filepath.IsAbs(dir):
		return fmt.Errorf("the global %s %q is relative, so it names no single directory; change it or install without --global", hooksPathKey, dir)
	case set:
		a.printf(a.env.Stderr, noteHooks+"the global %s is already %s; the hooks go there and the setting stays\n", hooksPathKey, dir)
	case gitx.ExitCode(err) != 1:
		return fmt.Errorf("read the global %s: %w", hooksPathKey, err)
	default:
		home := a.env.Getenv("HOME")
		if !filepath.IsAbs(home) {
			return fmt.Errorf("HOME %q is not absolute", home)
		}
		dir = filepath.Join(home, ".config", "git", "hooks")
	}
	if err := a.writeGitHooks(dir, force, dryRun); err != nil || set {
		return err
	}
	if dryRun {
		a.printf(a.env.Stdout, "would set git config --global %s %s\n", hooksPathKey, dir)
	} else {
		if _, err := a.env.Git.Run(ctx, a.env.Dir, "config", "--global", hooksPathKey, dir); err != nil {
			return fmt.Errorf("set the global %s: %w", hooksPathKey, err)
		}
		a.printf(a.env.Stdout, "set git config --global %s %s\n", hooksPathKey, dir)
	}
	a.printf(a.env.Stderr, noteHooks+"with a global %s, git no longer runs the hooks in .git/hooks of any repository\n", hooksPathKey)
	return nil
}

// hookStep is what the install does with one hook file.
type hookStep struct {
	path string
	// verb is empty when the file stays as it is.
	verb string
	data []byte
	mode fs.FileMode
}

// writeGitHooks installs the git hooks into dir. It changes nothing when one of them is refused.
func (a *app) writeGitHooks(dir string, force, dryRun bool) error {
	var steps []hookStep
	var refused []string
	for _, h := range gitHooks() {
		data, err := hooks.Files.ReadFile(h.name)
		if err != nil {
			return fmt.Errorf("read the example %s: %w", h.name, err)
		}
		step := hookStep{path: filepath.Join(dir, h.name), data: data, mode: gitHookMode}
		_, err = os.Lstat(step.path)
		if errors.Is(err, fs.ErrNotExist) {
			step.verb = "write"
			steps = append(steps, step)
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", step.path, err)
		}
		old, err := os.ReadFile(step.path) // #nosec G304 -- a hook in the hooks directory of git
		// A dangling link is a hook of another tool.
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("read %s: %w", step.path, err)
		}
		switch {
		case strings.Contains(string(old), h.marker):
			info, err := os.Stat(step.path)
			if err != nil {
				return fmt.Errorf("read %s: %w", step.path, err)
			}
			switch {
			case info.Mode()&execBits != 0:
			case string(old) == string(data):
				step.verb = "make executable"
			default:
				a.printf(a.env.Stderr, warnPrefix+"%s is not executable, so git skips it\n", step.path)
			}
		case force:
			step.verb = "replace"
		default:
			refused = append(refused, fmt.Sprintf("%s is not a collab hook. Add these lines to it:\n%s", step.path, h.chain))
		}
		steps = append(steps, step)
	}
	if len(refused) > 0 {
		// Not fail: it joins the lines that the user must copy.
		a.printf(a.env.Stderr, "%s\n", strings.Join(refused, "\n"))
		return errors.New("nothing installed; chain the hooks as shown, or use --force to replace them")
	}
	for _, s := range steps {
		if err := a.applyHookStep(s, dryRun); err != nil {
			return err
		}
	}
	return nil
}

func (a *app) applyHookStep(s hookStep, dryRun bool) error {
	switch {
	case s.verb == "":
		a.printf(a.env.Stdout, "unchanged %s\n", s.path)
		return nil
	case dryRun:
		a.printf(a.env.Stdout, "would %s %s\n", s.verb, s.path)
		return nil
	case s.verb == "make executable":
		if err := os.Chmod(s.path, s.mode); err != nil {
			return fmt.Errorf("make %s executable: %w", s.path, err)
		}
	default:
		// The rename replaces a link and leaves the linked file alone.
		if err := replaceFile(s.path, s.data, s.mode); err != nil {
			return err
		}
	}
	a.printf(a.env.Stdout, "%s\n", s.path)
	return nil
}
