package diffx_test

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/diffx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

// A user setting that joins or pads hunks must not change the parsed diff.
func TestDiffIgnoresUserContext(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		config []string
		env    []string
	}{
		{name: "interHunkContext", config: []string{"config", "diff.interHunkContext", "5"}},
		{name: "GIT_DIFF_OPTS", env: []string{"GIT_DIFF_OPTS=--unified=3"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := testrepo.New(t)
			r.Write("f", "1\n2\n3\n4\n5\n6\n")
			base := r.Commit("base", "f")
			r.Write("f", "1\nb\n3\n4\ne\n6\n")
			head := r.Commit("head", "f")
			if tc.config != nil {
				r.Run(tc.config...)
			}
			git := gitx.Exec{Env: slices.Concat(r.Env, tc.env)}

			files, err := diffx.Diff(context.Background(), git, r.Dir, base, head)

			require.NoError(t, err)
			require.Len(t, files, 1)
			require.Len(t, files[0].Hunks, 2)
			assert.Equal(t, []string{"b"}, files[0].Hunks[0].Added)
			assert.Equal(t, []string{"e"}, files[0].Hunks[1].Added)
		})
	}
}
