package task_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const intakeConfig = baseConfig + "protect:\n  - lean4\nintake:\n  - pattern: \"feat/*\"\n    scope: [pkg/a, docs]\n    max: 2\n"

// remote makes a clone of the fixture repository, registers it as origin and returns its path.
func (f *fixture) remote(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "remote")
	f.Run("clone", "-q", f.Dir, dir)
	f.Run("remote", "add", "origin", dir)
	return dir
}

// remoteBranch commits files on a new branch of the remote clone.
func (f *fixture) remoteBranch(t *testing.T, dir, name string, files map[string]string) string {
	t.Helper()
	f.RunIn(dir, "checkout", "-q", "-b", name, "main")
	sha := f.commitIn(t, dir, name, files)
	f.RunIn(dir, "checkout", "-q", "main")
	return sha
}

func (f *fixture) intake(in task.IntakeInput) ([]task.IntakeBranch, error) {
	if in.Remote == "" {
		in.Remote = "origin"
	}
	return task.Intake(context.Background(), f.Deps, f.Dir, in)
}

func TestAdoptFetchesFromRemote(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	dir := f.remote(t)
	tip := f.remoteBranch(t, dir, "feat/x", map[string]string{"pkg/a/x.txt": "x\n"})

	got, err := task.Adopt(context.Background(), f.Deps, f.Dir, task.AdoptInput{
		ID: "x", Ref: "feat/x", Remote: "origin", Owner: "tester", Scope: []string{"pkg/a"},
	})

	require.NoError(t, err)
	assert.Equal(t, tip, f.RunIn(got.Worktree, "rev-parse", "HEAD"))
	ev := f.entries(t)[0]
	assert.Equal(t, "origin feat/x", ev.Fields[task.FieldRef])
	assert.Equal(t, tip, ev.Fields[task.FieldSHA])
}

func TestAdoptFetchRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.remote(t)
	tests := []struct {
		wantErr           error
		name, remote, ref string
	}{
		{name: "bad option-like remote", remote: "--upload-pack=x", ref: "feat/x", wantErr: task.ErrBadRef},
		{name: "bad option-like branch", remote: "origin", ref: "-x", wantErr: task.ErrBadRef},
		{name: "bad missing branch", remote: "origin", ref: "nope"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := task.Adopt(context.Background(), f.Deps, f.Dir, task.AdoptInput{
				ID: "x", Ref: tt.ref, Remote: tt.remote, Scope: []string{"pkg/a"},
			})
			require.Error(t, err)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			}
		})
	}
	assert.Empty(t, f.entries(t))
}

func TestProposeScope(t *testing.T) {
	t.Parallel()
	tests := []struct {
		files       map[string]string
		name        string
		live        []string
		wantScope   []string
		wantBlocked []string
	}{
		{
			name:      "good top-level directories and files",
			files:     map[string]string{"pkg/a/x.txt": "x\n", "pkg/a/y.txt": "y\n", "docs/g.md": "g\n", "README.md": "r\n"},
			wantScope: []string{"README.md", "docs", "pkg"},
		},
		{
			name:      "good descends below a prefix that a live task holds",
			files:     map[string]string{"pkg/a/x.txt": "x\n", "pkg/c/z.txt": "z\n"},
			live:      []string{"pkg/b"},
			wantScope: []string{"pkg/a", "pkg/c"},
		},
		{
			name:        "bad path that a live task holds is blocked",
			files:       map[string]string{"pkg/a/x.txt": "x\n", "docs/g.md": "g\n"},
			live:        []string{"pkg/a"},
			wantScope:   []string{"docs"},
			wantBlocked: []string{"pkg/a/x.txt"},
		},
		{
			name:      "edge shared path needs no claim",
			files:     map[string]string{"go.mod": "module m\n", "docs/g.md": "g\n"},
			wantScope: []string{"docs"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			dir := f.remote(t)
			f.remoteBranch(t, dir, "feat/x", tt.files)
			for i, p := range tt.live {
				f.start(t, string(rune('l'+i)), p)
			}

			got, err := task.Propose(context.Background(), f.Deps, f.Dir, task.ProposeInput{Ref: "feat/x", Remote: "origin"})

			require.NoError(t, err)
			assert.Equal(t, tt.wantScope, got.Scope)
			assert.Equal(t, tt.wantBlocked, got.Blocked)
			assert.Empty(t, f.Run("branch", "--list", "agent/x"), "propose adopts nothing")
		})
	}
}

func TestIntakeReport(t *testing.T) {
	t.Parallel()
	f := newFixture(t, intakeConfig)
	dir := f.remote(t)
	f.remoteBranch(t, dir, "feat/clean", map[string]string{"pkg/a/x.txt": "x\n"})
	f.remoteBranch(t, dir, "feat/prot", map[string]string{"lean4/m.lean": "m\n", "docs/g.md": "g\n"})
	f.remoteBranch(t, dir, "other/skip", map[string]string{"docs/s.md": "s\n"})
	f.start(t, "live", "docs")
	before := f.Run("for-each-ref", "--format=%(refname)")

	got, err := f.intake(task.IntakeInput{})

	require.NoError(t, err)
	require.Len(t, got, 2, "only branches that match a configured pattern")
	clean, prot := got[0], got[1]
	assert.Equal(t, "feat/clean", clean.Name)
	assert.Equal(t, []string{"pkg/a", "docs"}, clean.Configured)
	assert.Equal(t, []string{"pkg"}, clean.Proposed)
	assert.Empty(t, clean.Protected)
	assert.Empty(t, clean.Skipped)
	assert.Equal(t, "feat/prot", prot.Name)
	assert.Equal(t, []string{"lean4/m.lean"}, prot.Protected)
	assert.Equal(t, []string{"docs/g.md (task live)"}, prot.Held)
	assert.Equal(t, []string{"lean4"}, prot.Proposed)
	assert.Equal(t, before, f.Run("for-each-ref", "--format=%(refname)"), "a report changes no ref")
	assert.Empty(t, f.get(t, "live").Detail)
}

func TestIntakeReportShowsConflicts(t *testing.T) {
	t.Parallel()
	f := newFixture(t, intakeConfig)
	live := f.start(t, "live", "pkg/b")
	f.commitIn(t, live.Worktree, "mine", map[string]string{"pkg/b/x.go": "package mine\n"})
	dir := f.remote(t)
	f.remoteBranch(t, dir, "feat/c", map[string]string{"pkg/b/x.go": "package theirs\n"})

	got, err := f.intake(task.IntakeInput{Pattern: "feat/*"})

	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Len(t, got[0].Conflicts, 1)
	assert.Equal(t, "live", got[0].Conflicts[0].B)
	assert.Equal(t, []string{"pkg/b/x.go"}, got[0].Conflicts[0].Files)
}

func TestIntakeNeedsAPattern(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.remote(t)

	_, err := f.intake(task.IntakeInput{})
	require.ErrorIs(t, err, task.ErrNoPattern)

	_, err = f.intake(task.IntakeInput{Pattern: "[", Adopt: false})
	require.Error(t, err)

	_, err = f.intake(task.IntakeInput{Remote: "--x", Pattern: "*"})
	require.ErrorIs(t, err, task.ErrBadRef)
}

func TestIntakeAdopt(t *testing.T) {
	t.Parallel()
	f := newFixture(t, intakeConfig)
	dir := f.remote(t)
	ok1 := f.remoteBranch(t, dir, "feat/one", map[string]string{"pkg/a/1.txt": "1\n"})
	f.remoteBranch(t, dir, "feat/two", map[string]string{"docs/2.md": "2\n"})
	f.remoteBranch(t, dir, "feat/three", map[string]string{"pkg/a/3.txt": "3\n"})
	f.remoteBranch(t, dir, "feat/prot", map[string]string{"lean4/m.lean": "m\n"})
	f.remoteBranch(t, dir, "feat/wide", map[string]string{"cmd/main.go": "package main\n"})
	f.remoteBranch(t, dir, "other/unlisted", map[string]string{"pkg/a/u.txt": "u\n"})

	got, err := f.intake(task.IntakeInput{Adopt: true, Owner: "bot"})

	require.NoError(t, err)
	byName := map[string]task.IntakeBranch{}
	for _, b := range got {
		byName[b.Name] = b
	}
	require.Len(t, byName, 5, "a branch outside every pattern is not listed")
	assert.Equal(t, "feat-one", byName["feat/one"].TaskID)
	assert.Empty(t, byName["feat/prot"].TaskID)
	assert.Contains(t, byName["feat/prot"].Skipped, "protected path lean4/m.lean")
	assert.Contains(t, byName["feat/wide"].Skipped, "outside the configured scope pkg/a, docs: cmd/main.go")
	assert.Empty(t, byName["feat/two"].TaskID)
	assert.Contains(t, byName["feat/two"].Skipped, "clashes with a live task", "one scope serves one task at a time")
	first := f.get(t, "feat-one")
	assert.Equal(t, registry.StateActive, first.State)
	assert.Equal(t, []string{"pkg/a", "docs"}, first.Scope)
	assert.Equal(t, "bot", first.Owner)
	assert.Equal(t, ok1, f.RunIn(first.Worktree, "rev-parse", "HEAD"))

	var journalled []registry.Entry
	for _, e := range f.entries(t) {
		if e.Event == task.EventIntakeAdopted {
			journalled = append(journalled, e)
		}
	}
	require.Len(t, journalled, 1)
	assert.Equal(t, map[string]string{task.FieldRemote: "origin", task.FieldBranch: "feat/one", task.FieldSHA: ok1}, journalled[0].Fields)
}

func TestIntakeAdoptSkipsAdoptedCommit(t *testing.T) {
	t.Parallel()
	f := newFixture(t, intakeConfig)
	dir := f.remote(t)
	f.remoteBranch(t, dir, "feat/one", map[string]string{"pkg/a/1.txt": "1\n"})
	first, err := f.intake(task.IntakeInput{Adopt: true})
	require.NoError(t, err)
	require.Equal(t, "feat-one", first[0].TaskID)
	_, err = task.Abandon(context.Background(), f.Deps, f.Dir, "feat-one")
	require.NoError(t, err)

	again, err := f.intake(task.IntakeInput{Adopt: true})

	require.NoError(t, err)
	require.Len(t, again, 1)
	assert.Empty(t, again[0].TaskID)
	assert.Contains(t, again[0].Skipped, "already adopted")

	f.RunIn(dir, "checkout", "-q", "feat/one")
	f.commitIn(t, dir, "more", map[string]string{"pkg/a/more.txt": "m\n"})
	f.RunIn(dir, "checkout", "-q", "main")
	moved, err := f.intake(task.IntakeInput{Adopt: true})
	require.NoError(t, err)
	assert.NotEmpty(t, moved[0].Skipped, "the branch id is still in use by the abandoned worktree")
}

func TestIntakeAdoptNeedsRule(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	dir := f.remote(t)
	f.remoteBranch(t, dir, "feat/one", map[string]string{"pkg/a/1.txt": "1\n"})

	_, err := f.intake(task.IntakeInput{Adopt: true, Pattern: "feat/*"})

	require.ErrorIs(t, err, task.ErrNoRule, "--pattern alone never adopts: a rule must cover the branch")
}

func TestIntakeAdoptHonoursMax(t *testing.T) {
	t.Parallel()
	cfg := "shared:\n  - pkg/s\nintake:\n  - pattern: \"feat/*\"\n    scope: [pkg/s]\n    max: 2\n"
	f := newFixture(t, cfg)
	dir := f.remote(t)
	for _, n := range []string{"a", "b", "c"} {
		f.remoteBranch(t, dir, "feat/"+n, map[string]string{"pkg/s/" + n + ".txt": n + "\n"})
	}

	got, err := f.intake(task.IntakeInput{Adopt: true})

	require.NoError(t, err)
	require.Len(t, got, 3)
	assert.Equal(t, "feat-a", got[0].TaskID)
	assert.Equal(t, "feat-b", got[1].TaskID)
	assert.Empty(t, got[2].TaskID)
	assert.Contains(t, got[2].Skipped, "max")
}
