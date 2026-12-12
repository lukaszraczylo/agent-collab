package config_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

const fullYAML = `
base: develop
gates: ["make check", "go vet ./..."]
shared: ["CHANGELOG.md", "./docs/"]
generated:
  - path: go.sum
    regenerate: "go mod tidy"
ratchet: ["deadcode ./..."]
`

func TestParse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		in      string
		wantErr string
		want    config.Config
	}{
		{
			name: "good full file",
			in:   fullYAML,
			want: config.Config{
				Base:       "develop",
				ReuseGreen: config.ReuseOff,
				Gates:      []string{"make check", "go vet ./..."},
				Shared:     []string{"CHANGELOG.md", "docs"},
				Generated:  []config.Generated{{Path: "go.sum", Regenerate: "go mod tidy"}},
				Ratchet:    []string{"deadcode ./..."},
			},
		},
		{
			name: "good keep is normalised",
			in:   "keep: [\"./notes/\", \".env\"]\n",
			want: config.Config{Base: "main", ReuseGreen: config.ReuseOff, Keep: []string{"notes", ".env"}},
		},
		{name: "good strict true", in: "strict: true\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff, Strict: true}},
		{name: "good strict false", in: "strict: false\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff}},
		{name: "edge strict absent defaults to false", in: "base: dev\n", want: config.Config{Base: "dev", ReuseGreen: config.ReuseOff}},
		{name: "bad strict string", in: "strict: maybe\n", wantErr: "strict"},
		{name: "bad strict yes is not a bool", in: "strict: \"yes\"\n", wantErr: "strict"},
		{name: "bad strict number", in: "strict: 1\n", wantErr: "strict"},
		{name: "bad strict list", in: "strict: [true]\n", wantErr: "strict"},
		{name: "good gate_timeout", in: "gate_timeout: 45m\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff, GateTimeout: 45 * time.Minute}},
		{name: "edge gate_timeout zero means no limit", in: "gate_timeout: 0\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff}},
		{name: "bad gate_timeout without unit", in: "gate_timeout: 45\n", wantErr: "gate_timeout"},
		{name: "bad gate_timeout negative", in: "gate_timeout: -1m\n", wantErr: "gate_timeout"},
		{name: "bad gate_timeout word", in: "gate_timeout: soon\n", wantErr: "gate_timeout"},
		{name: "good reuse_green shadow", in: "reuse_green: shadow\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseShadow}},
		{name: "good reuse_green on", in: "reuse_green: on\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOn}},
		{name: "good reuse_green off", in: "reuse_green: off\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff}},
		{name: "bad reuse_green value", in: "reuse_green: always\n", wantErr: "reuse_green"},
		{name: "good require_green", in: "require_green: true\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff, RequireGreen: true}},
		{name: "good artifacts normalised", in: "artifacts: [\"./client/test-results/\"]\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff, Artifacts: []string{"client/test-results"}}},
		{name: "bad artifacts escape", in: "artifacts: [\"../x\"]\n", wantErr: "artifacts[0]"},
		{name: "bad keep escape", in: "keep: [\"../x\"]\n", wantErr: "keep[0]"},
		{name: "edge empty file gives defaults", in: "", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff}},
		{name: "edge comment only gives defaults", in: "# nothing\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff}},
		{name: "edge empty base falls back to main", in: "base: \"\"\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff}},
		{name: "bad unknown key", in: "bse: main\n", wantErr: "bse"},
		{name: "bad unknown nested key", in: "generated:\n  - path: a\n    regenerate: b\n    extra: c\n", wantErr: "extra"},
		{name: "bad malformed yaml", in: "base: [\n", wantErr: ".collab.yaml"},
		{name: "bad shared absolute", in: "shared: [\"/etc\"]\n", wantErr: "shared[0]"},
		{name: "bad shared escape", in: "shared: [\"a\", \"../b\"]\n", wantErr: "shared[1]"},
		{name: "bad generated missing regenerate", in: "generated:\n  - path: go.sum\n", wantErr: "generated[0]"},
		{name: "bad generated missing path", in: "generated:\n  - regenerate: x\n", wantErr: "generated[0]"},
		{name: "bad generated path escape", in: "generated:\n  - path: ../x\n    regenerate: y\n", wantErr: "generated[0].path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := config.Parse([]byte(tt.in))
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, *got)
		})
	}
}

func TestGeneratedPaths(t *testing.T) {
	t.Parallel()
	c, err := config.Parse([]byte("generated:\n  - {path: go.sum, regenerate: a}\n  - {path: ./api/gen/, regenerate: b}\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"go.sum", "api/gen"}, c.GeneratedPaths())

	empty, err := config.Parse(nil)
	require.NoError(t, err)
	assert.Empty(t, empty.GeneratedPaths())
}

func TestLoadFile(t *testing.T) {
	t.Parallel()
	t.Run("good file present", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, config.FileName), []byte(fullYAML), 0o600))
		c, err := config.LoadFile(dir)
		require.NoError(t, err)
		assert.Equal(t, "develop", c.Base)
	})
	t.Run("bad file missing is ErrNotEnabled", func(t *testing.T) {
		t.Parallel()
		_, err := config.LoadFile(t.TempDir())
		require.ErrorIs(t, err, config.ErrNotEnabled)
	})
	t.Run("bad invalid content is not ErrNotEnabled", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, config.FileName), []byte("nope: 1\n"), 0o600))
		_, err := config.LoadFile(dir)
		require.Error(t, err)
		assert.NotErrorIs(t, err, config.ErrNotEnabled)
	})
	t.Run("edge path is a directory", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, config.FileName), 0o700))
		_, err := config.LoadFile(dir)
		require.Error(t, err)
		assert.NotErrorIs(t, err, config.ErrNotEnabled)
	})
}

func TestLoadRef(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := testrepo.New(t)
	before := r.Run("rev-parse", "HEAD")
	r.Write(config.FileName, fullYAML)
	r.Commit("enable collab", config.FileName)

	t.Run("good ref with file", func(t *testing.T) {
		t.Parallel()
		c, err := config.LoadRef(ctx, r.Git, r.Dir, "main")
		require.NoError(t, err)
		assert.Equal(t, "develop", c.Base)
		assert.Equal(t, []string{"go.sum"}, c.GeneratedPaths())
	})
	t.Run("bad ref without file is ErrNotEnabled", func(t *testing.T) {
		t.Parallel()
		_, err := config.LoadRef(ctx, r.Git, r.Dir, before)
		require.ErrorIs(t, err, config.ErrNotEnabled)
	})
	t.Run("bad unknown ref is a real error", func(t *testing.T) {
		t.Parallel()
		_, err := config.LoadRef(ctx, r.Git, r.Dir, "no-such-ref")
		require.Error(t, err)
		assert.NotErrorIs(t, err, config.ErrNotEnabled)
	})
	t.Run("edge file only on disk is ErrNotEnabled", func(t *testing.T) {
		t.Parallel()
		other := testrepo.New(t)
		other.Write(config.FileName, "base: x\n")
		_, err := config.LoadRef(ctx, other.Git, other.Dir, "HEAD")
		require.ErrorIs(t, err, config.ErrNotEnabled)
	})
	t.Run("edge invalid content in ref", func(t *testing.T) {
		t.Parallel()
		bad := testrepo.New(t)
		bad.Write(config.FileName, "bogus: 1\n")
		bad.Commit("bad config", config.FileName)
		_, err := config.LoadRef(ctx, bad.Git, bad.Dir, "HEAD")
		require.Error(t, err)
		assert.NotErrorIs(t, err, config.ErrNotEnabled)
	})
}
