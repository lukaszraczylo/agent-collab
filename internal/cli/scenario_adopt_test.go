package cli_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

// plainBranch creates branch name from main with one commit of files, using plain git in a scratch worktree.
func (h *harness) plainBranch(name string, files map[string]string) string {
	h.t.Helper()
	scratch := filepath.Join(h.t.TempDir(), "scratch")
	h.gitIn(h.repo.Dir, "worktree", "add", "-b", name, scratch, "main")
	sha := h.commitIn(scratch, name+" work", files)
	h.gitIn(h.repo.Dir, "worktree", "remove", "--force", scratch)
	return sha
}

func (h *harness) adopt(id, ref string, scopes ...string) result {
	h.t.Helper()
	args := []string{"adopt", id, "--branch", ref}
	for _, s := range scopes {
		args = append(args, "--scope", s)
	}
	return h.base(args...)
}

func TestScenarioAdoptSubmitLand(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	tip := h.plainBranch("legacy", map[string]string{"pkg/b/x.txt": "x\n"})
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/y.txt": "y\n"})
	h.mustOK(h.base("land"))

	r := h.mustOK(h.adopt("b", "legacy", "pkg/b"))
	wt := strings.TrimSpace(r.out)
	assert.Equal(t, filepath.Join(h.repo.Dir, ".worktrees", "b"), wt)
	assert.Contains(t, r.err, "collab: adopted b on agent/b from legacy ("+tip[:8]+"), base ")
	assert.Contains(t, r.err, "scope pkg/b")

	h.mustOK(h.cli(wt, "", "sync"))
	h.mustOK(h.cli(wt, "", "submit"))
	land := h.base("land")

	assert.Equal(t, cli.ExitOK, land.code, land.out+land.err)
	assert.Contains(t, land.out, "b: landed")
	assert.Equal(t, "x\n", h.readFile("pkg/b/x.txt"))
	assert.Equal(t, "y\n", h.readFile("pkg/a/y.txt"))
	events := map[string]int{}
	for _, e := range h.journal() {
		if e.Task == "b" {
			events[e.Event]++
		}
	}
	assert.Equal(t, 1, events["adopted"])
	assert.Equal(t, 0, events["started"])
}

func TestScenarioAdoptRevertGuard(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.plainBranch("legacy", map[string]string{"pkg/b/x.txt": "x\n"})
	wtA := h.start("a", "pkg/a")
	h.commitIn(wtA, "a adds lines", map[string]string{"shared.txt": sharedSeed + "a-one\na-two\n"})
	h.mustOK(h.cli(wtA, "", "submit"))
	h.mustOK(h.base("land"))
	landedA := h.mainTip()
	wt := strings.TrimSpace(h.mustOK(h.adopt("b", "legacy", "pkg/b")).out)
	h.mustOK(h.cli(wt, "", "sync"))
	h.commitIn(wt, "b rewrites shared", map[string]string{"shared.txt": sharedSeed})
	h.mustOK(h.cli(wt, "", "submit"))
	before := h.mainTip()

	r := h.base("land")

	assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
	assert.Contains(t, r.out, "b: rejected")
	assert.Contains(t, r.out, "revert-guard")
	assert.Contains(t, r.out, landedA[:7])
	assert.Equal(t, before, h.mainTip())
}

func TestScenarioAdoptRefusals(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.plainBranch("legacy", map[string]string{"pkg/b/x.txt": "x\n", "docs/out.md": "o\n"})
	h.start("a", "pkg/a")

	t.Run("out of scope path", func(t *testing.T) {
		r := h.adopt("b", "legacy", "pkg/b")
		assert.Equal(t, cli.ExitError, r.code)
		assert.Empty(t, r.out)
		assert.Contains(t, r.err, "docs/out.md")
		assert.Empty(t, h.gitIn(h.repo.Dir, "branch", "--list", "agent/b"))
	})
	t.Run("scope held by a live task", func(t *testing.T) {
		r := h.adopt("c", "legacy", "pkg/a", "docs")
		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, `task "a"`)
	})
	t.Run("missing branch flag", func(t *testing.T) {
		r := h.base("adopt", "d", "--scope", "pkg/b")
		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, "--branch")
	})
	t.Run("start still works beside adopt", func(t *testing.T) {
		wt := h.start("e", "pkg/e")
		assert.DirExists(t, wt)
		require.NotEmpty(t, h.gitIn(h.repo.Dir, "branch", "--list", "agent/e"))
	})
}

// remoteClone clones the repository, registers the clone as origin and returns its path.
func (h *harness) remoteClone() string {
	h.t.Helper()
	dir := filepath.Join(h.t.TempDir(), "remote")
	h.gitIn(h.repo.Dir, "clone", "-q", h.repo.Dir, dir)
	h.gitIn(h.repo.Dir, "remote", "add", "origin", dir)
	return dir
}

func (h *harness) remoteBranch(dir, name string, files map[string]string) string {
	h.t.Helper()
	h.gitIn(dir, "checkout", "-q", "-b", name, "main")
	sha := h.commitIn(dir, name+" work", files)
	h.gitIn(dir, "checkout", "-q", "main")
	return sha
}

func TestScenarioAdoptFetch(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	remote := h.remoteClone()
	tip := h.remoteBranch(remote, "feat/x", map[string]string{"pkg/b/x.txt": "x\n"})

	r := h.mustOK(h.base("adopt", "b", "--fetch", "origin", "--branch", "feat/x", "--scope", "pkg/b"))

	assert.Contains(t, r.err, "collab: adopted b on agent/b from origin feat/x ("+tip[:8]+")")
	assert.Equal(t, tip, h.gitIn(strings.TrimSpace(r.out), "rev-parse", "HEAD"))

	missing := h.base("adopt", "c", "--fetch", "origin", "--branch", "nope", "--scope", "pkg/c")
	assert.Equal(t, cli.ExitError, missing.code)
}

func TestScenarioAdoptPropose(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.start("live", "pkg/b")
	remote := h.remoteClone()
	h.remoteBranch(remote, "feat/x", map[string]string{"pkg/a/x.txt": "x\n", "pkg/c/y.txt": "y\n", "docs/g.md": "g\n"})

	tests := [][]string{
		{"adopt", "--fetch", "origin", "--branch", "feat/x", "--scope", "propose"},
		{"adopt", "ignored", "--fetch", "origin", "--branch", "feat/x", "--propose"},
	}
	for _, args := range tests {
		r := h.mustOK(h.base(args...))
		assert.Equal(t, "proposed scope: docs, pkg/a, pkg/c\n", r.out, args)
	}
	assert.NotContains(t, h.gitIn(h.repo.Dir, "branch", "--list"), "agent/ignored", "propose adopts nothing")
}

func TestScenarioIntake(t *testing.T) {
	t.Parallel()
	cfg := configYAML + "protect:\n  - lean4\nintake:\n  - pattern: \"feat/*\"\n    scope: [pkg/b]\n"
	h := newHarness(t, cfg, map[string]string{"gate.sh": gateScript, "shared.txt": sharedSeed, "pkg/.keep": ""})
	remote := h.remoteClone()
	h.remoteBranch(remote, "feat/ok", map[string]string{"pkg/b/x.txt": "x\n"})
	h.remoteBranch(remote, "feat/prot", map[string]string{"lean4/m.lean": "m\n"})

	report := h.mustOK(h.base("intake"))
	assert.Contains(t, report.out, "origin/feat/ok ")
	assert.Contains(t, report.out, "proposed scope: pkg")
	assert.Contains(t, report.out, "protected paths: lean4/m.lean")
	assert.NotContains(t, h.gitIn(h.repo.Dir, "branch", "--list"), "agent/", "a report adopts nothing")

	adopt := h.base("intake", "--adopt")
	assert.Equal(t, cli.ExitIncomplete, adopt.code, "a refused branch makes the exit incomplete: "+adopt.out+adopt.err)
	assert.Contains(t, adopt.out, "adopted as feat-ok, scope pkg/b")
	assert.Contains(t, adopt.out, "skipped: changes protected path lean4/m.lean")
	assert.Equal(t, 1, countEvents(h, "intake-adopted"))

	none := h.base("intake", "--pattern", "zzz/*")
	assert.Equal(t, cli.ExitOK, none.code)
	assert.Contains(t, none.out, "no matching branches")
}

func TestScenarioIntakeNeedsPatternOrRule(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.remoteClone()

	r := h.base("intake")

	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, "no branch pattern")
	assert.Equal(t, cli.ExitError, h.base("intake", "extra").code)
}
