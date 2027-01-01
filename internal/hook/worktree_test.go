package hook_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/hook"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestCheckWorktree(t *testing.T) {
	t.Parallel()
	sources := []hook.WorktreeSource{hook.SourceAgent, hook.SourceEnter, hook.SourceGit}

	t.Run("good no git anywhere, no subprocess", func(t *testing.T) {
		t.Parallel()
		d, err := hook.CheckWorktree(context.Background(), noGit{t}, open, t.TempDir(), hook.SourceAgent)
		require.NoError(t, err)
		assert.True(t, d.Allow)
	})
	t.Run("good repo without .collab.yaml, no subprocess", func(t *testing.T) {
		t.Parallel()
		e := newPlain(t)
		for _, src := range sources {
			d, err := hook.CheckWorktree(context.Background(), noGit{t}, open, e.Dir, src)
			require.NoError(t, err)
			assert.True(t, d.Allow)
		}
	})
	t.Run("good .collab.yaml that is not committed does not enable", func(t *testing.T) {
		t.Parallel()
		e := newPlain(t)
		e.Write(".collab.yaml", cfgYAML)
		d, err := hook.CheckWorktree(context.Background(), e.Git, open, e.Dir, hook.SourceGit)
		require.NoError(t, err)
		assert.True(t, d.Allow)
	})
	t.Run("bad enabled repo with no live task denies every source", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		want := map[hook.WorktreeSource]string{
			hook.SourceAgent: "isolation",
			hook.SourceEnter: "EnterWorktree",
			hook.SourceGit:   "git worktree add",
		}
		for _, src := range sources {
			d, err := hook.CheckWorktree(context.Background(), e.Git, open, e.Dir, src)
			require.NoError(t, err)
			assert.False(t, d.Allow)
			assert.Contains(t, d.Reason, want[src])
			assert.Contains(t, d.Reason, "collab start")
			if src == hook.SourceGit {
				assert.Contains(t, d.Reason, "literal path")
			}
		}
	})
	t.Run("bad subdirectory of an enabled repo is denied", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.Write("pkg/a/x.go", "package a\n")
		d, err := hook.CheckWorktree(context.Background(), e.Git, open, filepath.Join(e.Dir, "pkg", "a"), hook.SourceAgent)
		require.NoError(t, err)
		assert.False(t, d.Allow)
	})
	t.Run("bad task worktree of an enabled repo is denied", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		d, err := hook.CheckWorktree(context.Background(), e.Git, open, wt, hook.SourceGit)
		require.NoError(t, err)
		assert.False(t, d.Allow)
	})
	t.Run("edge detached checkout with no live task is allowed", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		wt := e.worktree(t, "probe", "")
		d, err := hook.CheckWorktree(context.Background(), e.Git, open, wt, hook.SourceGit)
		require.NoError(t, err)
		assert.True(t, d.Allow)
	})
	t.Run("edge directory that does not exist yet", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		d, err := hook.CheckWorktree(context.Background(), e.Git, open, filepath.Join(e.Dir, "new", "dir"), hook.SourceAgent)
		require.NoError(t, err)
		assert.False(t, d.Allow)
	})
}

func TestWorktreeAddDirs(t *testing.T) {
	t.Parallel()
	const cwd = "/repo"
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	here, other := t.TempDir(), t.TempDir()
	file := filepath.Join(here, "f")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	sub := filepath.Join(here, "sub")
	require.NoError(t, os.Mkdir(sub, 0o700))
	cases := []struct {
		name    string
		command string
		want    []string
	}{
		{"good plain add", "git worktree add -b feat ../feat", []string{"/repo"}},
		{"good add after other commands", "git fetch -q && git worktree add .worktrees/x origin/main", []string{"/repo"}},
		{"good -C sets the directory", "git -C /other worktree add wt", []string{"/other"}},
		{"good relative -C joins the working directory", "git -C sub/mod worktree add wt", []string{"/repo/sub/mod"}},
		{"good cd before the add", "cd /elsewhere && git worktree add wt", []string{"/elsewhere"}},
		{"good relative cd, then -C", "cd a; git -C b worktree add wt", []string{"/repo/b", "/repo/a/b"}},
		{"good global options before the subcommand", "git -c core.fsmonitor=false --no-pager worktree add wt", []string{"/repo"}},
		{"good environment assignment before git", "GIT_TRACE=1 git worktree add wt", []string{"/repo"}},
		{"good subshell", "(cd /x && git worktree add wt)", []string{"/x"}},
		{"good two adds", "git worktree add a\ngit worktree add b", []string{"/repo", "/repo"}},
		{"good quoted path with a space", `git -C "/my repo" worktree add wt`, []string{"/my repo"}},
		{"good braces of a variable stay in the word", "git -C ${ROOT}/x worktree add wt", []string{"/repo/${ROOT}/x"}},
		{"good add inside a loop body", "for d in a b; do git worktree add $d; done", []string{"/repo"}},
		{"good add inside a group", "{ git worktree add x; }", []string{"/repo"}},
		{"good add after then", "if true; then git worktree add x; fi", []string{"/repo"}},
		{"good line continuation", "git worktree \\\n  add wt", []string{"/repo"}},
		{"good env wrapper with an assignment", "env GIT_TRACE=1 git worktree add wt", []string{"/repo"}},
		{"good env wrapper with an option value", "env -u HOME git -C /x worktree add wt", []string{"/x"}},
		{"good nohup wrapper", "nohup git worktree add wt", []string{"/repo"}},
		{"good nice wrapper with a priority", "nice -n 5 git worktree add wt", []string{"/repo"}},
		{"good timeout wrapper", "timeout 60 git worktree add wt", []string{"/repo"}},
		{"good xargs wrapper", "echo wt | xargs git worktree add", []string{"/repo"}},
		{"good sudo wrapper", "sudo -u build git worktree add wt", []string{"/repo"}},
		{"good backquoted substitution", "echo `git worktree add wt`", []string{"/repo"}},
		{"bad wrapper around another program", "env git status && nohup echo worktree", nil},
		{"bad detached add is not reported", "git worktree add --detach /tmp/probe", nil},
		{"bad short detach flag is not reported", "git worktree add -d /tmp/probe HEAD", nil},
		{"bad other worktree subcommands", "git worktree list && git worktree remove x && git worktree prune", nil},
		{"bad the words in a commit message", `git commit -m "docs: say git worktree add; git worktree add x"`, nil},
		{"bad the words in single quotes", `grep -n 'git worktree add' README.md`, nil},
		{"bad the words in a heredoc", "cat > notes.md <<'EOF'\ngit worktree add x\nEOF\ngit status", nil},
		{"bad the words in an indented heredoc", "cat <<-EOF\n\tgit worktree add x\n\tEOF\necho done", nil},
		{"bad another program", "echo git worktree add x", nil},
		{"bad no worktree word at all", "git status && make check", nil},
		{"good git by full path", "/usr/bin/git worktree add wt", []string{"/repo"}},
		{"good wrapper and git by full path", "/usr/bin/env /opt/homebrew/bin/git worktree add wt", []string{"/repo"}},
		{"good add as an if condition", "if git worktree add wt; then echo ok; fi", []string{"/repo"}},
		{"good add as an elif condition", "if false; then :; elif git worktree add wt; then :; fi", []string{"/repo"}},
		{"good add as a while condition", "while git worktree add wt; do :; done", []string{"/repo"}},
		{"good add as an until condition", "until git worktree add wt; do :; done", []string{"/repo"}},
		{"good apostrophe in a comment", "# don't stop\ngit worktree add wt", []string{"/repo"}},
		{"good apostrophe in a trailing comment", "git fetch # it's quick\ngit worktree add wt", []string{"/repo"}},
		{"bad add in a comment", "ls # ; git worktree add wt", nil},
		{"edge hash inside a word is not a comment", "echo a#b; git worktree add wt", []string{"/repo"}},
		{"good variable assigned in the command", `D=/tmp/x; git -C "$D" worktree add wt`, []string{"/tmp/x"}},
		{"good braced variable after cd", "D=/tmp/x && cd ${D}/y && git worktree add wt", []string{"/tmp/x/y"}},
		{"edge command substitution stays unresolved", `D=$(mktemp -d); git -C "$D" worktree add wt`, []string{"/repo/$D"}},
		{"edge reassigned variable stays unresolved", `D=/tmp/x; false && D=/y; git -C "$D" worktree add wt`, []string{"/repo/$D"}},
		{"edge loop variable stays unresolved", `D=/tmp/x; for D in .; do git -C "$D" worktree add wt; done`, []string{"/repo/$D"}},
		{"edge prefix assignment does not expand", `D=/tmp/x git -C "$D" worktree add wt`, []string{"/repo/$D"}},
		{"good add after a comment inside backquotes", "echo `true # note`; git worktree add wt", []string{"/repo"}},
		{"good add after an escaped backquote in a backquoted comment", "echo `true # \\` x`; git worktree add wt", []string{"/repo"}},
		{"good add after a hash in a parameter expansion", "echo ${v:- #}; git worktree add wt", []string{"/repo"}},
		{"good add after a nested parameter expansion", "echo ${v:-${w} #}; git worktree add wt", []string{"/repo"}},
		{"good apostrophe in a comment in a substitution in a parameter", "echo ${v:-$(true # don't\n)}; git worktree add wt", []string{"/repo"}},
		{"bad add in a comment after a parameter expansion", "echo ${v} # ; git worktree add wt", nil},
		{"good continuation inside the word worktree", "git work\\\ntree add wt", []string{"/repo"}},
		{"good continuation inside double quotes", "git \"work\\\ntree\" add wt", []string{"/repo"}},
		{"good quotes inside the word worktree", `git work''tree add wt`, []string{"/repo"}},
		{"edge assignment before && runs", `D=/x && git -C "$D" worktree add wt`, []string{"/x"}},
		{"edge assignment after a redirection chain runs", `true 2>&1; D=/x; git -C "$D" worktree add wt`, []string{"/x"}},
		{"edge assignment after a closed subshell runs", `(true); D=/x; git -C "$D" worktree add wt`, []string{"/x"}},
		{"edge assignment after && is not trusted", "false && D=/x; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment after || is not trusted", "true || D=/x; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment after && and a newline is not trusted", "false &&\nD=/x; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment after && and a comment is not trusted", "false && # c\nD=/x; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in a subshell is not trusted", "(D=/x); git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in a later line of a subshell is not trusted", "(true; D=/x); git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment piped onward is not trusted", "D=/x | cat; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment piped into is not trusted", "true | D=/x; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment piped with |& is not trusted", "D=/x |& cat; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in the background is not trusted", "D=/x & wait; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in a background list is not trusted", "D=/x && true & wait; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in a background group is not trusted", "D=/x && { true; } & wait; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in a condition is not trusted", "if false; then D=/x; fi; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in a later line of a branch is not trusted", "if false\nthen\nD=/x\nfi; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in a case is not trusted", "case a in b) D=/x;; esac; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in a loop is not trusted", "while false; do D=/x; done; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in a group is not trusted", "false && { true; D=/x; }; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in a function is not trusted", "f() { D=/x; }; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in a substitution is not trusted", "echo $(D=/x); git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in backquotes is not trusted", "echo `D=/x`; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment as an argument after a substitution is not trusted", "echo $(true) D=/x; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment as an argument after backquotes is not trusted", "echo `true` D=/x; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment as a prefix of a backquoted program is not trusted", "D=/x `echo echo`; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge assignment in a parameter expansion is not trusted", "echo ${v:-;D=/x}; git -C \"$D\" worktree add wt", []string{"/repo/$D"}},
		{"edge HOME assignment that may not run is not expanded", `false && HOME=/x; git -C "$HOME" worktree add wt`, []string{"/repo/$HOME"}},
		{"edge cd in a subshell does not move", "(cd /n); git worktree add w", []string{"/repo"}},
		{"edge cd in a substitution does not move", "echo $(cd /n); git worktree add w", []string{"/repo"}},
		{"edge cd in backquotes does not move", "echo `cd /n`; git worktree add w", []string{"/repo"}},
		{"edge cd after && keeps the old directory too", "false && cd /n; git worktree add w", []string{"/repo", "/n"}},
		{"edge cd after || keeps the old directory too", "true || cd /n; git worktree add w", []string{"/repo", "/n"}},
		{"bad cd that || skips before an add", "true || cd /n && git worktree add w", []string{"/repo", "/n"}},
		{"bad pushd that || skips before an add", "true || pushd " + here + " && git worktree add w", []string{"/repo", here}},
		{"bad group that || skips before an add", "true || { cd /n; } && git worktree add w", []string{"/repo", "/n"}},
		{"bad cd back with a dash", "cd /n; cd - && git worktree add w", []string{"/repo", "/n", "/repo/-"}},
		{"bad cd back from outside into the last directory", "cd /r; cd /r/sub; cd -; git worktree add w", []string{"/repo", "/r", "/r/sub", "/repo/-"}},
		{"bad cd back with an option", "cd /n; cd -P - && git worktree add w", []string{"/repo", "/n", "/repo/-"}},
		{"bad cd back with a tilde dash", "cd /n; cd ~- && git worktree add w", []string{"/repo", "/n", "/repo/~-"}},
		{"bad cd back with OLDPWD", `cd /n; cd "$OLDPWD" && git worktree add w`, []string{"/repo", "/n", "/repo/$OLDPWD"}},
		{"good OLDPWD that the command sets", "OLDPWD=/x; cd $OLDPWD && git worktree add w", []string{"/x"}},
		{"edge cd after && does not carry over ||", "false && cd /n || git worktree add w", []string{"/repo", "/n"}},
		{"edge cd after && does not carry through a later group", "false && cd /n; (true) && git worktree add w", []string{"/repo", "/n"}},
		{"edge cd in a condition keeps the old directory too", "if false; then cd /n; fi; git worktree add w", []string{"/repo", "/n"}},
		{"edge cd in a pipeline keeps the old directory too", "cd /n | cat; git worktree add w", []string{"/repo", "/n"}},
		{"edge cd in the background keeps the old directory too", "cd /n & git worktree add w", []string{"/repo", "/n"}},
		{"good cd chained to the add moves", "true && cd /n && git worktree add w", []string{"/n"}},
		{"good cd chained to an add in a subshell", "true && cd /n && (git worktree add w)", []string{"/n"}},
		{"good cd inside a subshell moves there", "(cd /n; git worktree add w)", []string{"/repo", "/n"}},
		{"edge variable read in a loop condition", "D=/n; while read D; do :; done; git -C \"$D\" worktree add w", []string{"/repo/$D"}},
		{"edge variable read with a prefix assignment", "D=/n; IFS= read -r D; git -C \"$D\" worktree add w", []string{"/repo/$D"}},
		{"edge variable appended to", "D=/n; D+=/b; git -C \"$D\" worktree add w", []string{"/repo/$D"}},
		{"edge HOME appended to", "HOME+=/b; git -C \"$HOME\" worktree add w", []string{"/repo/$HOME"}},
		{"good add after an appending prefix assignment", "D+=x git worktree add w", []string{"/repo"}},
		{"good add after a heredoc operator in a parameter expansion", "echo ${v:-<<x}\ngit worktree add w", []string{"/repo"}},
		{"edge empty command", "", nil},
		{"edge add after a heredoc ends", "cat <<EOF\nx\nEOF\ngit worktree add wt", []string{"/repo"}},
		{"edge here-string is not a heredoc", "cat <<< x; git worktree add wt", []string{"/repo"}},
		{"edge unterminated quote", `git commit -m "git worktree add`, nil},
		{"edge option value that looks like a subcommand", "git --git-dir worktree worktree add wt", []string{"/repo"}},
		{"edge detach after the separator is a path", "git worktree add -- --detach", []string{"/repo"}},
		{"good cd after --", "cd -- " + here + " && git worktree add w", []string{here}},
		{"good cd with -P", "cd -P " + here + " && git worktree add w", []string{here}},
		{"edge cd with only a flag does not move", "cd -P && git worktree add w", []string{"/repo"}},
		{"edge cd to the previous directory stays unresolved", "cd - && git worktree add w", []string{"/repo", "/repo/-"}},
		{"bad cd -@ is not an option", "cd -@ " + here + " && git worktree add w", []string{"/repo/-@"}},
		{"bad cd -e is not an option in zsh", "cd -e " + here + " && git worktree add w", []string{"/repo/-e"}},
		{"bad cd to a quoted tilde", `cd "~" && git worktree add w`, []string{"/repo/~"}},
		{"bad cd to an escaped tilde", `cd \~ && git worktree add w`, []string{"/repo/~"}},
		{"bad cd to a tilde from a variable", `D="~"; cd $D && git worktree add w`, []string{"/repo/~"}},
		{"edge cd after -- to a missing directory", "cd -- /n && git worktree add w", []string{"/repo", "/n"}},
		{"edge cd after -- with a second operand", "cd -- " + here + " x; git worktree add w", []string{"/repo", here}},
		{"edge command cd after -- can stay", "command cd -- " + here + "; git worktree add w", []string{"/repo", here}},
		{"good cd to a bare tilde", "cd ~ && git worktree add w", []string{home}},
		{"good -C with a bare tilde", "git -C ~ worktree add w", []string{home}},
		{"good pushd to a literal directory", "pushd " + here + " && git worktree add w", []string{here}},
		{"good pushd after --", "pushd -- " + here + " && git worktree add w", []string{here}},
		{"good pushd with redirections", "pushd " + here + " >/dev/null 2> /dev/null && git worktree add w", []string{here}},
		{"bad pushd to a missing directory", "pushd /n; git worktree add w", []string{"/repo", "/n"}},
		{"bad pushd to a file", "pushd " + file + "; git worktree add w", []string{"/repo", file}},
		{"bad pushd through a missing directory", "pushd " + here + "/n/..; git worktree add w", []string{"/repo", here}},
		{"bad pushd with a second operand", "pushd " + here + " x; git worktree add w", []string{"/repo", here}},
		{"bad pushd with a trailing -n", "pushd " + here + " -n; git worktree add w", []string{"/repo", here}},
		{"bad pushd with # inside a word", "pushd " + here + "#x; git worktree add w", []string{"/repo", here + "#x"}},
		{"bad pushd with a redirection and a newline", "pushd /n 2>/dev/null\ngit worktree add w", []string{"/repo", "/n"}},
		{"bad pushd with ||", "pushd /n || git worktree add w", []string{"/repo", "/n"}},
		{"bad command pushd", "command pushd " + here + "; git worktree add w", []string{"/repo", here}},
		{"edge popd keeps the pushed-from directory", "pushd " + here + "; popd; git worktree add w", []string{here, "/repo"}},
		{"edge popd after two pushd keeps both", "pushd " + here + "; pushd " + other + "; popd; git worktree add w", []string{other, "/repo", here}},
		{"edge pushd rotation keeps the pushed-from directory", "pushd " + here + "; pushd +1; git worktree add w", []string{here, "/repo"}},
		{"edge pushd in a subshell does not move", "(pushd /n); git worktree add w", []string{"/repo"}},
		{"bad detach in a flag group", "git worktree add -fd /tmp/probe", nil},
		{"bad detach in a quiet flag group", "git worktree add -qd /tmp/probe", nil},
		{"bad short help", "git worktree add -h", nil},
		{"bad long help", "git worktree add --help", nil},
		{"edge d in a branch name is not a detach", "git worktree add -bd ../w", []string{"/repo"}},
		{"edge help as an option value is not help", "git worktree add --reason --help ../w", []string{"/repo"}},
		{"edge $PWD stays unresolved", `git -C "$PWD" worktree add w`, []string{"/repo/$PWD"}},
		{"edge unset variable stays unresolved", `git -C "$NOPE" worktree add w`, []string{"/repo/$NOPE"}},
		{"edge cd to a substitution stays unresolved", `cd "$(git rev-parse --show-toplevel)" && git worktree add w`, []string{"/repo/$(git rev-parse --show-toplevel)"}},
		{"edge mktemp directory stays unresolved", "T=$(mktemp -d ./XXXXXX); git -C $T worktree add w", []string{"/repo/$T"}},
		{"edge pushd to an unset variable stays unresolved", `pushd "$NOPE" && git worktree add w`, []string{"/repo", "/repo/$NOPE"}},
		{"bad pushd - goes back", "cd " + here + "; pushd - && git worktree add w", []string{here, "/repo/-"}},
		{"good pushd - to a directory that the command left", "cd " + here + "; cd " + other + "; pushd - && git worktree add w", []string{here}},
		{"bad -C OLDPWD after a cd", "cd " + here + `; git -C "$OLDPWD" worktree add w`, []string{here + "/$OLDPWD", "/repo"}},
		{"bad -C tilde dash after a cd", "cd " + here + "; git -C ~-/x worktree add w", []string{here + "/~-/x", "/repo/x"}},
		{"bad -C OLDPWD that the command does not show", `git -C "$OLDPWD" worktree add w`, []string{"/repo/$OLDPWD", "/repo"}},
		{"bad -C OLDPWD after another command", "cd " + here + `; make; git -C "$OLDPWD" worktree add w`, []string{here + "/$OLDPWD", "/repo"}},
		{"good cd - back to a directory that the command entered", "cd " + here + " && cd " + sub + " && cd - && git worktree add w", []string{here}},
		{"good cd - after separate commands", "cd " + here + "; cd " + other + "; cd - >/dev/null; git worktree add w", []string{here}},
		{"bad cd - after another command", "cd " + here + "; cd " + other + "; z; cd - && git worktree add w", []string{other, "/repo/-"}},
		{"bad cd - after a skippable cd", "cd " + here + " && cd " + other + "; cd - && git worktree add w", []string{here, other, "/repo/-"}},
		{"bad cd - after an assignment of OLDPWD", "cd " + here + "; OLDPWD=/n; cd - && git worktree add w", []string{here, "/repo/-"}},
		{"bad cd - after a bare cd", "cd " + here + "; cd; cd - && git worktree add w", []string{here, "/repo/-"}},
		{"good cd in a subshell after ||", "x || (cd " + here + " && git worktree add w)", []string{here}},
		{"bad negated cd in a subshell after ||", "x || (! cd " + here + " && git worktree add w)", []string{"/repo", here}},
		{"bad cd in a subshell after || that ; follows", "x || (cd " + here + "; git worktree add w)", []string{"/repo", here}},
		{"good add after a shift in an arithmetic expansion", "echo $((1<<2))\ngit worktree add w", []string{"/repo"}},
		{"good add after a shift in an arithmetic command", "(( x <<= 1 ))\ngit worktree add w", []string{"/repo"}},
		{"good add after a shift in a for loop", "for ((i=0;i<(1<<2);i++)); do :; done\ngit worktree add w", []string{"/repo"}},
		{"bad words in a heredoc of two subshells", "((cat <<EOF\ngit worktree add x\nEOF\n) )", nil},
		{"bad negated cd before ||", "! cd " + here + " || git worktree add w", []string{"/repo", here}},
		{"bad negated cd before ;", "! cd " + here + "; git worktree add w", []string{"/repo", here}},
		{"bad cd to a missing directory before ;", "cd /n; git worktree add w", []string{"/repo", "/n"}},
		{"bad cd to a missing directory before ||", "cd /n || git worktree add w", []string{"/repo", "/n"}},
		{"good cd to a missing directory before &&", "cd /n && git worktree add w", []string{"/n"}},
		{"edge cd to a directory that mkdir creates", "mkdir x && cd x; git worktree add w", []string{"/repo", "/repo/x"}},
		{"edge cd on its own line after mkdir", "mkdir x\ncd x\ngit worktree add w", []string{"/repo/x"}},
		{"edge cd to a directory that git creates", "git clone u x\ncd x\ngit worktree add w", []string{"/repo/x"}},
		{"edge cd to a directory that a quoted substitution creates", `v="$(mkdir x)"; cd x; git worktree add w`, []string{"/repo/x"}},
		{"good cd to a missing directory after a literal assignment", "v=1; cd /n; git worktree add w", []string{"/repo", "/n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, hook.WorktreeAddDirs(tc.command, cwd))
		})
	}
}

func TestWorktreeAddDirsKeepsGuardedDirsOverTheCap(t *testing.T) {
	t.Parallel()
	guarded := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(guarded, ".git"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(guarded, ".collab.yaml"), nil, 0o600))
	var many strings.Builder
	for i := range 20 {
		fmt.Fprintf(&many, " || cd /n%d", i)
	}

	newest := hook.WorktreeAddDirs("x"+many.String()+" || cd "+guarded+"; git worktree add w", "/repo")
	oldest := hook.WorktreeAddDirs("x"+many.String()+"; git worktree add w", guarded)

	assert.Contains(t, newest, guarded)
	assert.Contains(t, oldest, guarded)
	assert.Contains(t, oldest, "/n19")
}

// Each cd here adds a directory, so the guard is over its cap for most of the command.
func TestWorktreeAddDirsStaysFastOverTheCap(t *testing.T) {
	t.Parallel()
	cwd, err := os.Getwd()
	require.NoError(t, err)
	command := strings.Repeat("pushd sub; cd -; popd; ", 700) + "git worktree add y"
	start := time.Now()

	dirs := hook.WorktreeAddDirs(command, cwd)

	assert.Contains(t, dirs, cwd)
	assert.Less(t, time.Since(start), 5*time.Second)
}

// A link can point into a collab checkout at a directory that the command creates before its cd.
func TestWorktreeAddDirsKeepsADanglingLinkOverTheCap(t *testing.T) {
	t.Parallel()
	guarded, plain := t.TempDir(), t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(guarded, ".git"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(guarded, ".collab.yaml"), nil, 0o600))
	link, chain := filepath.Join(plain, "dangle"), filepath.Join(plain, "chain")
	require.NoError(t, os.Symlink(filepath.Join(guarded, "newdir"), link))
	require.NoError(t, os.Symlink(link, chain))
	var many strings.Builder
	for i := range 40 {
		fmt.Fprintf(&many, "true || cd %s/n%d; ", plain, i)
	}

	for _, dir := range []string{link, chain, link + "/sub"} {
		command := "mkdir -p " + guarded + "/newdir/sub; cd " + dir + "; " + many.String() + "git worktree add ../x"

		assert.Contains(t, hook.WorktreeAddDirs(command, plain), dir, dir)
	}
}
