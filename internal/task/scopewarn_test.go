package task_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/task"
)

func TestLooseScope(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "")
	f.Write("internal/task/amend.go", "package task\n")
	f.Write("docs/guide.md", "x\n")
	base := f.Commit("files", "internal/task/amend.go", "docs/guide.md")
	tests := []struct {
		name   string
		prefix []string
		want   []string
	}{
		{name: "good directory prefix", prefix: []string{"internal/task"}},
		{name: "good exact file", prefix: []string{"internal/task/amend.go"}},
		{name: "good new file in a known directory", prefix: []string{"internal/task/new.go"}},
		{name: "good new directory", prefix: []string{"lean4/Collab"}},
		{name: "good root", prefix: []string{"."}},
		{
			name:   "bad file-name prefix",
			prefix: []string{"internal/task/amend"},
			want:   []string{`scope prefix "internal/task/amend" covers no tracked path; prefixes match whole path components, so it does not cover "internal/task/amend.go"`},
		},
		{
			name:   "bad directory-name prefix",
			prefix: []string{"do", "internal/task"},
			want:   []string{`scope prefix "do" covers no tracked path; prefixes match whole path components, so it does not cover "docs/guide.md"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := task.LooseScope(context.Background(), f.Git, f.Dir, base, tt.prefix)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestLooseScopeBadRev(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "")
	_, err := task.LooseScope(context.Background(), f.Git, f.Dir, "0000000000000000000000000000000000000000", []string{"x"})
	require.Error(t, err)
}
