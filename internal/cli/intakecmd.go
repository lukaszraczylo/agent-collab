package cli

import (
	"context"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const defaultRemote = "origin"

func (a *app) intakeCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("intake")
	remote := fs.String("remote", defaultRemote, "remote to list")
	pattern := fs.String("pattern", "", "glob over branch names (path.Match: * stops at /); default the patterns of the intake config")
	adopt := fs.Bool("adopt", false, "adopt the branches that an intake rule of the config covers")
	owner := fs.String("owner", "", "task owner of adopted branches; default $COLLAB_OWNER, then $USER")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) > 0 {
		return a.usageError("intake takes no arguments")
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	branches, err := task.Intake(ctx, a.taskDeps(commonDir), a.env.Dir, task.IntakeInput{
		Remote: *remote, Pattern: *pattern, Owner: a.owner(*owner), Adopt: *adopt,
	})
	if err != nil {
		return a.fail(err)
	}
	return a.printIntake(branches, *adopt)
}

// printIntake prints one block per branch. With adopt, a branch that was refused makes the exit code incomplete.
func (a *app) printIntake(branches []task.IntakeBranch, adopt bool) int {
	w := a.env.Stdout
	if len(branches) == 0 {
		a.printf(w, "no matching branches\n")
		return ExitOK
	}
	refused := false
	for _, b := range branches {
		a.printf(w, "%s/%s %s\n", b.Remote, b.Name, short(b.SHA))
		switch {
		case b.TaskID != "":
			a.printf(w, "  adopted as %s, scope %s\n", b.TaskID, strings.Join(b.Configured, scopeListSep))
		case b.Skipped != "":
			a.printf(w, "  skipped: %s\n", b.Skipped)
			refused = refused || adopt
		}
		a.printIntakeDetail(b)
	}
	if refused {
		return ExitIncomplete
	}
	return ExitOK
}

func (a *app) printIntakeDetail(b task.IntakeBranch) {
	w := a.env.Stdout
	list := func(label string, items []string) {
		if len(items) > 0 {
			a.printf(w, "  %s: %s\n", label, strings.Join(items, scopeListSep))
		}
	}
	list("configured scope", b.Configured)
	list("proposed scope", b.Proposed)
	list("no free prefix for", b.Blocked)
	list("held by live tasks", b.Held)
	list("protected paths", b.Protected)
	for _, p := range b.Conflicts {
		a.printf(w, "  conflicts with %s: %s\n", p.B, strings.Join(p.Files, scopeListSep))
	}
}
