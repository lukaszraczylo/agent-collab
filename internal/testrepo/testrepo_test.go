package testrepo_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

func TestNew(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)

	t.Run("good initial commit on main", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "main", r.Run("symbolic-ref", "--short", "HEAD"))
		assert.Equal(t, "1", r.Run("rev-list", "--count", "HEAD"))
	})
	t.Run("good dir is symlink-resolved", func(t *testing.T) {
		t.Parallel()
		resolved, err := filepath.EvalSymlinks(r.Dir)
		require.NoError(t, err)
		assert.Equal(t, resolved, r.Dir)
	})
	t.Run("good hermetic identity and no signing", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "Collab Test", r.Run("log", "-1", "--format=%an"))
		assert.Empty(t, r.Run("log", "-1", "--format=%GG"))
		assert.Contains(t, r.Env, "GIT_CONFIG_GLOBAL=/dev/null")
	})
}

func TestWriteAndCommit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		rel       string
		wantInLog string
	}{
		{name: "good top-level file", rel: "a.txt", wantInLog: "a.txt"},
		{name: "edge nested new dirs", rel: "x/y/z.txt", wantInLog: "x/y/z.txt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := testrepo.New(t)
			r.Write(tt.rel, "body\n")
			r.Write("untouched.txt", "stays untracked\n")
			sha := r.Commit("add", tt.rel)

			assert.Equal(t, sha, r.Run("rev-parse", "HEAD"))
			assert.Equal(t, tt.wantInLog, r.Run("show", "--name-only", "--format=", "HEAD"))
			assert.Equal(t, "?? untouched.txt", r.Run("status", "--short"))
		})
	}
	t.Run("edge deletion is staged", func(t *testing.T) {
		t.Parallel()
		r := testrepo.New(t)
		require.NoError(t, os.Remove(filepath.Join(r.Dir, "README.md")))
		r.Commit("rm", "README.md")
		assert.Equal(t, "README.md", strings.TrimSpace(r.Run("show", "--diff-filter=D", "--name-only", "--format=", "HEAD")))
	})
}
