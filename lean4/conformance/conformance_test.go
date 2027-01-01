// Package conformance pins the Go behaviour that the Lean model in lean4/Collab states.
package conformance

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/lukaszraczylo/agent-collab/internal/hook"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

// Lean: Collab.Shell.
func TestWorktreeAddDetection(t *testing.T) {
	t.Parallel()
	for command, detected := range map[string]bool{
		"git worktree add ../x":                     true,
		"git worktree \\\nadd ../x":                 true,
		"env GIT_TRACE=1 git worktree add ../x":     true,
		"nohup git worktree add ../x":               true,
		"echo `git worktree add ../x`":              true,
		"nice -n 5 git worktree add ../x":           true,
		"if git worktree add ../x; then :; fi":      true,
		"/usr/bin/git worktree add ../x":            true,
		"/usr/bin/env git worktree add ../x":        true,
		"echo a#; git worktree add ../x":            true,
		"git worktree add --detach ../x":            false,
		"git worktree add -d ../x":                  false,
		"git worktree add -fd ../x":                 false,
		"git worktree add --help":                   false,
		"git worktree add -h":                       false,
		"git worktree add --reason --detach ../x":   true,
		"git worktree add -b -d ../x":               true,
		"git worktree add -fb -d ../x":              true,
		"git worktree add -bd ../x":                 true,
		"git worktree add -- --detach":              true,
		"env git status; nohup echo worktree":       false,
		"git status # git worktree add ../x":        false,
		"echo `true # note`; git worktree add ../x": true,
		"echo ${v:- #}; git worktree add ../x":      true,
		"git work\\\ntree add ../x":                 true,
		"D+=x git worktree add ../x":                true,
		"echo ${v:-<<x}\ngit worktree add ../x":     true,
	} {
		assert.Equal(t, detected, len(hook.WorktreeAddDirs(command, "/repo")) > 0, "%q", command)
	}
}

// Lean: Collab.Shell.and_or_untrusted, Collab.Shell.subshell_assignment_untrusted.
func TestAssignmentTrust(t *testing.T) {
	t.Parallel()
	for command, dir := range map[string]string{
		`D=/x; git -C "$D" worktree add w`:          "/x",
		`D=/x && git -C "$D" worktree add w`:        "/x",
		`false && D=/x; git -C "$D" worktree add w`: "/repo/$D",
		`(D=/x); git -C "$D" worktree add w`:        "/repo/$D",
		`D=/x | cat; git -C "$D" worktree add w`:    "/repo/$D",
		`D=/x & git -C "$D" worktree add w`:         "/repo/$D",
		`{ D=/x; }; git -C "$D" worktree add w`:     "/repo/$D",
		`D=/x; D+=/y; git -C "$D" worktree add w`:   "/repo/$D",
	} {
		assert.Equal(t, []string{dir}, hook.WorktreeAddDirs(command, "/repo"), "%q", command)
	}
}

// The model omits `cd` tracking, so no theorem covers these.
func TestDirectoryTracking(t *testing.T) {
	t.Parallel()
	for command, dirs := range map[string][]string{
		`cd /n && git worktree add w`:        {"/n"},
		`(cd /n); git worktree add w`:        {"/repo"},
		`false && cd /n; git worktree add w`: {"/repo", "/n"},
	} {
		assert.Equal(t, dirs, hook.WorktreeAddDirs(command, "/repo"), "%q", command)
	}
}

// Lean: Collab.Policy.queue_hold_catches_case_variant, Collab.Scope.allowed_implies_by.
func TestAllowedLetterCase(t *testing.T) {
	t.Parallel()
	protected := []string{"infra"}
	assert.False(t, scope.Allowed("Infra/x.txt", protected))
	assert.True(t, scope.AllowedFold("Infra/x.txt", protected))
	assert.True(t, scope.AllowedFold("infra/x.txt", protected))
}
