package hook_test

import (
	"context"
	"path/filepath"
	"testing"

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
		{"good relative cd, then -C", "cd a; git -C b worktree add wt", []string{"/repo/a/b"}},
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
		{"edge cd after && does not carry over ||", "false && cd /n || git worktree add w", []string{"/repo", "/n"}},
		{"edge cd after && does not carry through a later group", "false && cd /n; (true) && git worktree add w", []string{"/repo", "/n"}},
		{"edge cd in a condition keeps the old directory too", "if false; then cd /n; fi; git worktree add w", []string{"/repo", "/n"}},
		{"edge cd in a pipeline keeps the old directory too", "cd /n | cat; git worktree add w", []string{"/repo", "/n"}},
		{"edge cd in the background keeps the old directory too", "cd /n & git worktree add w", []string{"/repo", "/n"}},
		{"good cd chained to the add moves", "true && cd /n && git worktree add w", []string{"/n"}},
		{"good cd chained to an add in a subshell", "true && cd /n && (git worktree add w)", []string{"/n"}},
		{"good cd inside a subshell moves there", "(cd /n; git worktree add w)", []string{"/n"}},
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, hook.WorktreeAddDirs(tc.command, cwd))
		})
	}
}
