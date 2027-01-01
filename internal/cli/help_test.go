package cli_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

// versionGit reports a fixed git version and counts the version queries.
type versionGit struct {
	gitx.Runner
	out      string
	versions atomic.Int64
}

func (v *versionGit) Run(ctx context.Context, dir string, args ...string) (string, error) {
	if len(args) == 1 && args[0] == "version" {
		v.versions.Add(1)
		return v.out, nil
	}
	return v.Runner.Run(ctx, dir, args...)
}

func (h *harness) withGit(g gitx.Runner) *harness {
	c := *h
	c.git = g
	return &c
}

// A value that looks like a help flag belongs to its flag.
func TestHelpFlagAsScopeValuePrintsHelp(t *testing.T) {
	t.Parallel()
	h := newCollab(t)

	for _, args := range [][]string{{"start", "x", "--scope", "-h"}, {"start", "x", "-scope", "--help"}} {
		r := h.cli(h.repo.Dir, "", args...)

		assert.Equal(t, cli.ExitOK, r.code, "%v: %s", args, r.err)
		assert.Contains(t, r.out, "usage: collab start", args)
	}
	assert.Contains(t, h.base("status").out, "no tasks")
}

func TestHelpFlagAsValueRunsTheCommand(t *testing.T) {
	t.Parallel()
	h := newCollab(t)

	r := h.cli(h.repo.Dir, "", "submit", "missing", "--reason", "-h")

	assert.Equal(t, cli.ExitError, r.code, r.out)
	assert.NotContains(t, r.out, "usage: collab submit")
}

func TestCommandHelp(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	tests := []struct {
		name  string
		flags []string
	}{
		{name: "start", flags: []string{"--scope", "--owner", "--gate"}},
		{name: "intake", flags: []string{"[--owner <name>]"}},
		{name: "submit", flags: []string{"--supersedes", "--reason"}},
		{name: "sync"},
		{name: "abandon"},
		{name: "land", flags: []string{"--wait"}},
		{name: "status", flags: []string{"--json", "--all"}},
		{name: "radar", flags: []string{"--quiet"}},
		{name: "doctor"},
		{name: "check-write"},
		{name: "check-commit", flags: []string{"  --merge"}},
		{name: "hook"},
		{name: "hooks", flags: []string{"--local", "--git", "--global", "--force", "--dry-run"}},
		{name: "peers"},
		{name: "handoff", flags: []string{"--scope", "--brief", "--gate"}},
		{name: "version"},
		{name: "help"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			forms := [][]string{{tc.name, "--help"}, {tc.name, "-h"}, {"help", tc.name}}
			var first string
			for _, args := range forms {
				r := h.cli(h.repo.Dir, "", args...)
				require.Equal(t, cli.ExitOK, r.code, "%v: %s", args, r.err)
				assert.Empty(t, r.err, args)
				assert.True(t, strings.HasPrefix(r.out, "usage: collab "+tc.name), "%v: %s", args, r.out)
				assert.Contains(t, r.out, "Flags:")
				assert.Contains(t, r.out, "-h, --help")
				assert.Contains(t, r.out, "Exit codes:")
				assert.Contains(t, r.out, "  0  ")
				for _, f := range tc.flags {
					assert.Contains(t, r.out, f, args)
				}
				if first == "" {
					first = r.out
				}
				assert.Equal(t, first, r.out, "all three forms print the same text")
			}
		})
	}
}

func TestCommandHelpNeedsNoRepositoryAndAnyGit(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	old := &versionGit{Runner: h.git, out: "git version 2.39.5"}
	r := h.withGit(old).cli(t.TempDir(), "", "land", "--help")
	assert.Equal(t, cli.ExitOK, r.code, r.err)
	assert.Contains(t, r.out, "--wait")
	assert.EqualValues(t, 0, old.versions.Load())
}

func TestCommandHelpExitCodes(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	r := h.base("help", "land")
	assert.Contains(t, r.out, "  3  ")
	r = h.base("help", "check-write")
	assert.Contains(t, r.out, "  2  ")
}

func TestHelpUnknownCommand(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	r := h.base("help", "bogus")
	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, `unknown command "bogus"`)
	assert.Empty(t, r.out)
	r = h.base("help", "land", "extra")
	assert.Equal(t, cli.ExitError, r.code)
}

func TestTopLevelHelpIsKept(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	r := h.base("help")
	assert.Equal(t, cli.ExitOK, r.code)
	assert.Contains(t, r.out, "usage: collab <command> [arguments]")
	assert.Contains(t, r.out, "Exit codes: 0 ok, 1 error")
}

func TestGitVersionGate(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	stopped := [][]string{
		{"status"}, {"land"}, {"start", "x", "--scope", "y"}, {"submit"}, {"sync"}, {"abandon", "x"}, {"radar"},
	}
	for _, args := range stopped {
		t.Run("old git stops "+args[0], func(t *testing.T) {
			t.Parallel()
			old := &versionGit{Runner: h.git, out: "git version 2.42.9"}
			r := h.withGit(old).base(args...)
			assert.Equal(t, cli.ExitError, r.code, r.out)
			assert.Equal(t, "collab: git 2.42 found; collab needs git 2.43 or later\n", r.err)
			assert.Empty(t, r.out)
		})
	}
	t.Run("doctor reports old git as a finding", func(t *testing.T) {
		t.Parallel()
		old := &versionGit{Runner: h.git, out: "git version 2.42.9"}
		r := h.withGit(old).base("doctor")
		assert.Equal(t, cli.ExitIncomplete, r.code, r.err)
		assert.Contains(t, r.out, "git-version: git: installed git 2.42 is older than the minimum 2.43")
	})
	t.Run("floor version passes", func(t *testing.T) {
		t.Parallel()
		ok := &versionGit{Runner: h.git, out: "git version 2.43.0"}
		r := h.withGit(ok).base("status")
		assert.Equal(t, cli.ExitOK, r.code, r.err)
		assert.EqualValues(t, 1, ok.versions.Load(), "checked once")
	})
	t.Run("hook commands and version never query git version", func(t *testing.T) {
		t.Parallel()
		old := &versionGit{Runner: h.git, out: "git version 2.39.5"}
		hh := h.withGit(old)
		for _, args := range [][]string{{"check-commit"}, {"check-write", "x.go"}, {"hook", "pre-write"}, {"version"}, {"help"}} {
			r := hh.base(args...)
			assert.NotContains(t, r.err, "collab needs git", args)
			assert.NotEqual(t, cli.ExitError, r.code, "%v: %s", args, r.err)
		}
		assert.EqualValues(t, 0, old.versions.Load())
	})
}
