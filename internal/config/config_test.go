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
		{name: "edge unknown key is a warning", in: "bse: main\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff, Warnings: []string{`.collab.yaml: line 1: unknown key "bse" is ignored`}}},
		{name: "edge unknown nested key is a warning", in: "generated:\n  - path: a\n    regenerate: b\n    extra: c\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff, Generated: []config.Generated{{Path: "a", Regenerate: "b"}}, Warnings: []string{".collab.yaml: line 4: unknown key generated[0].extra is ignored"}}},
		{name: "good protect normalised", in: "protect: [\"./tools/gate\"]\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff, Protect: []string{"tools/gate"}}},
		{name: "bad protect escape", in: "protect: [\"../x\"]\n", wantErr: "protect[0]"},
		{name: "good verify_ahead auto", in: "verify_ahead: auto\nverify_ahead_max_load: 8\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff, VerifyAhead: config.AheadAuto, AheadMaxLoad: 8}},
		{name: "bad verify_ahead value", in: "verify_ahead: always\n", wantErr: "verify_ahead"},
		{name: "bad verify_ahead_max_load negative", in: "verify_ahead_max_load: -1\n", wantErr: "verify_ahead_max_load"},
		{name: "good log_retention", in: "log_retention: 50\n", want: config.Config{Base: "main", ReuseGreen: config.ReuseOff, LogRetention: 50}},
		{name: "bad log_retention negative", in: "log_retention: -1\n", wantErr: "log_retention"},
		{name: "bad type of a known key", in: "gates: 3\n", wantErr: ".collab.yaml"},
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
				var pe *config.ParseError
				assert.ErrorAs(t, err, &pe, "every parse failure is a *ParseError")
				return
			}
			require.NoError(t, err)
			want := tt.want
			if want.VerifyAhead == "" {
				want.VerifyAhead = config.AheadOff
			}
			assert.Equal(t, want, *got)
		})
	}
}

func TestProtectedPaths(t *testing.T) {
	t.Parallel()
	c, err := config.Parse([]byte("protect: [tools/gate]\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{".collab.yaml", "tools/gate"}, c.ProtectedPaths())
	empty, err := config.Parse(nil)
	require.NoError(t, err)
	assert.Equal(t, []string{".collab.yaml"}, empty.ProtectedPaths())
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
		require.NoError(t, os.WriteFile(filepath.Join(dir, config.FileName), []byte("base: [\n"), 0o600))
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
		bad.Write(config.FileName, "gates: 3\n")
		bad.Commit("bad config", config.FileName)
		_, err := config.LoadRef(ctx, bad.Git, bad.Dir, "HEAD")
		require.Error(t, err)
		assert.NotErrorIs(t, err, config.ErrNotEnabled)
	})
}

func TestParseIntake(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		yaml     string
		wantErr  string
		wantWarn string
		want     []config.IntakeRule
	}{
		{name: "good no rules", yaml: "base: main\n"},
		{
			name: "good rule with default max",
			yaml: "intake:\n  - pattern: \"agent/*\"\n    scope: [./pkg/, docs]\n",
			want: []config.IntakeRule{{Pattern: "agent/*", Scope: []string{"pkg", "docs"}}},
		},
		{
			name: "good explicit max",
			yaml: "intake:\n  - pattern: x\n    scope: [a]\n    max: 2\n",
			want: []config.IntakeRule{{Pattern: "x", Scope: []string{"a"}, Max: 2}},
		},
		{name: "bad missing pattern", yaml: "intake:\n  - scope: [a]\n", wantErr: "intake[0].pattern"},
		{name: "bad glob", yaml: "intake:\n  - pattern: \"[\"\n    scope: [a]\n", wantErr: "intake[0].pattern"},
		{name: "bad no scope", yaml: "intake:\n  - pattern: x\n", wantErr: "intake[0] needs at least one scope"},
		{name: "bad escaping scope", yaml: "intake:\n  - pattern: x\n    scope: [../a]\n", wantErr: "intake[0].scope[0]"},
		{name: "bad negative max", yaml: "intake:\n  - pattern: x\n    scope: [a]\n    max: -1\n", wantErr: "intake[0].max"},
		{
			name: "edge unknown key in a rule warns", yaml: "intake:\n  - pattern: x\n    scope: [a]\n    maxx: 1\n",
			want:     []config.IntakeRule{{Pattern: "x", Scope: []string{"a"}}},
			wantWarn: "intake[0].maxx",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, err := config.Parse([]byte(tt.yaml))
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, c.Intake)
			if tt.wantWarn != "" {
				require.Len(t, c.Warnings, 1)
				assert.Contains(t, c.Warnings[0], tt.wantWarn)
			}
		})
	}
}

func TestIntakeRule(t *testing.T) {
	t.Parallel()
	assert.Equal(t, config.DefaultIntakeMax, config.IntakeRule{}.Limit())
	assert.Equal(t, 2, config.IntakeRule{Max: 2}.Limit())
	r := config.IntakeRule{Pattern: "agent/*"}
	assert.True(t, r.Matches("agent/x"))
	assert.False(t, r.Matches("agent/x/y"), "* stops at a slash")
	assert.False(t, config.IntakeRule{Pattern: "["}.Matches("["))
}
