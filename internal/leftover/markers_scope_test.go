package leftover_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/leftover"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

func TestMarkers(t *testing.T) {
	t.Parallel()
	const conflicted = "one\n<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> agent/x\ntwo\n"
	tests := []struct {
		name      string
		base      map[string]string
		change    map[string]string
		wantPaths []string
		wantLines []int
	}{
		{name: "bad markers added in a new file", change: map[string]string{"n.txt": conflicted},
			wantPaths: []string{"n.txt"}, wantLines: []int{2}},
		{name: "bad markers added to an existing file report the new-file line",
			base:      map[string]string{"f.txt": "a\nb\n"},
			change:    map[string]string{"f.txt": "a\nb\n" + conflicted},
			wantPaths: []string{"f.txt"}, wantLines: []int{4}},
		{name: "bad one finding per file even with both markers", change: map[string]string{"a": conflicted, "b": ">>>>>>> x\n"},
			wantPaths: []string{"a", "b"}, wantLines: []int{2, 1}},
		{name: "good markers already present at base are not findings",
			base:   map[string]string{"f.txt": conflicted},
			change: map[string]string{"f.txt": conflicted + "extra\n"}},
		{name: "good separator alone is not flagged", change: map[string]string{"f.txt": "=======\ntitle\n=======\n"}},
		{name: "good marker without trailing space is not flagged", change: map[string]string{"f.txt": "<<<<<<<\n>>>>>>>\n"}},
		{name: "edge deleted file with markers is skipped",
			base:   map[string]string{"f.txt": conflicted},
			change: map[string]string{"f.txt": deleteMarker}},
		{name: "edge binary file is skipped", change: map[string]string{"b.bin": "\x00<<<<<<< x\n"}},
		{name: "bad task-added -diff attribute does not hide markers",
			change:    map[string]string{".gitattributes": "n.txt -diff\n", "n.txt": conflicted},
			wantPaths: []string{"n.txt"}, wantLines: []int{2}},
		{name: "bad task-added binary attribute does not hide markers",
			change:    map[string]string{".gitattributes": "* binary\n", "n.txt": conflicted},
			wantPaths: []string{"n.txt"}, wantLines: []int{2}},
		{name: "bad -diff attribute at the base does not hide markers",
			base:      map[string]string{".gitattributes": "f.txt -diff\n", "f.txt": "a\n"},
			change:    map[string]string{"f.txt": "a\n" + conflicted},
			wantPaths: []string{"f.txt"}, wantLines: []int{3}},
		{name: "bad a NUL byte elsewhere in the file does not hide markers",
			change:    map[string]string{"n.txt": "\x00\n" + conflicted},
			wantPaths: []string{"n.txt"}, wantLines: []int{3}},
		{name: "edge path with space", change: map[string]string{"my dir/ü f.txt": conflicted},
			wantPaths: []string{"my dir/ü f.txt"}, wantLines: []int{2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, tt.base)
			head := f.commit(tt.change)
			got := run(t, leftover.Markers(f.repo.Git), f.input(head, registry.Task{}, &config.Config{}))
			require.Len(t, got, len(tt.wantPaths))
			for i, g := range got {
				assert.Equal(t, leftover.MarkersName, g.Check)
				assert.Equal(t, tt.wantPaths[i], g.Path)
				assert.Equal(t, tt.wantLines[i], g.Line)
				assert.False(t, g.Waived)
			}
		})
	}
	t.Run("good name", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "conflict-markers", leftover.Markers(nil).Name())
	})
}

func TestScope(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Shared:    []string{"go.sum"},
		Generated: []config.Generated{{Path: "gen"}},
	}
	task := registry.Task{Scope: []string{"src/a"}}
	tests := []struct {
		name      string
		base      map[string]string
		change    map[string]string
		scope     []string // nil selects the default scope
		others    []scope.Claim
		wantPaths []string
	}{
		{name: "good inside scope", change: map[string]string{"src/a/x.go": "x\n"}},
		{name: "good shared path", change: map[string]string{"go.sum": "x\n"}},
		{name: "good generated path", change: map[string]string{"gen/out.txt": "x\n"}},
		{name: "bad outside scope", change: map[string]string{"src/b/x.go": "x\n", "src/a/ok.go": "y\n"},
			wantPaths: []string{"src/b/x.go"}},
		{name: "bad sibling prefix is not covered", change: map[string]string{"src/ab/x.go": "x\n"},
			wantPaths: []string{"src/ab/x.go"}},
		{name: "bad deleted path outside scope", base: map[string]string{"other/x.go": "x\n"},
			change: map[string]string{"other/x.go": deleteMarker}, wantPaths: []string{"other/x.go"}},
		{name: "bad several outside paths, one finding each", change: map[string]string{"z": "1\n", "y": "2\n"},
			wantPaths: []string{"y", "z"}},
		{name: "bad own path that another live task also holds", change: map[string]string{"src/a/x.go": "x\n", "src/a/y.go": "y\n"},
			others: []scope.Claim{{Owner: "b", Prefixes: []string{"src/a/x.go"}}}, wantPaths: []string{"src/a/x.go"}},
		{name: "bad case variant of a path that another live task holds", scope: []string{"."},
			change: map[string]string{"Docs/a.md": "x\n"},
			others: []scope.Claim{{Owner: "b", Prefixes: []string{"docs"}}}, wantPaths: []string{"Docs/a.md"}},
		{name: "good shared path that another live task also holds", change: map[string]string{"go.sum": "x\n"},
			others: []scope.Claim{{Owner: "b", Prefixes: []string{"go.sum"}}}},
		{name: "edge root scope covers everything", scope: []string{"."},
			change: map[string]string{"any/where.go": "x\n"}},
		{name: "edge empty scope allows only shared and generated", scope: []string{},
			change: map[string]string{"a.go": "x\n", "go.sum": "y\n"}, wantPaths: []string{"a.go"}},
		{name: "edge path with space and non-ascii name outside scope", change: map[string]string{"dïr x/f g.txt": "x\n"},
			wantPaths: []string{"dïr x/f g.txt"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, tt.base)
			head := f.commit(tt.change)
			tk := task
			if tt.scope != nil {
				tk = registry.Task{Scope: tt.scope}
			}
			in := f.input(head, tk, cfg)
			in.Others = tt.others
			got := run(t, leftover.Scope(f.repo.Git), in)
			paths := make([]string, 0, len(got))
			for _, g := range got {
				assert.Equal(t, leftover.ScopeName, g.Check)
				paths = append(paths, g.Path)
			}
			assert.Equal(t, tt.wantPaths, nonNil(paths))
		})
	}
	for _, tt := range []struct{ name, path, want, not string }{
		{name: "bad case variant of a shared path names the spelling", path: "Go.sum", want: "letter case", not: "changed after"},
		{name: "bad drifted claim names the drift", path: "Docs/a.md", want: "changed after", not: "letter case"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, nil)
			head := f.commit(map[string]string{tt.path: "x\n"})
			in := f.input(head, registry.Task{Scope: []string{"."}}, cfg)
			in.Others = []scope.Claim{{Owner: "b", Prefixes: []string{"go.sum", "docs"}}}
			got := run(t, leftover.Scope(f.repo.Git), in)
			require.Len(t, got, 1)
			assert.Contains(t, got[0].Detail, tt.want)
			assert.NotContains(t, got[0].Detail, tt.not)
		})
	}
	t.Run("edge nil config", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, nil)
		head := f.commit(map[string]string{"src/a/x": "x\n", "go.sum": "y\n"})
		got := run(t, leftover.Scope(f.repo.Git), f.input(head, task, nil))
		require.Len(t, got, 1)
		assert.Equal(t, "go.sum", got[0].Path)
	})
}

func nonNil(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}
