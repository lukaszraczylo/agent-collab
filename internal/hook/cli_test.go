package hook_test

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
	"github.com/lukaszraczylo/agent-collab/internal/hook"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

type cliResult struct {
	out  string
	err  string
	code int
}

func (e *env) cli(dir, stdin string, getenv map[string]string, args ...string) cliResult {
	var out, errb bytes.Buffer
	code := cli.Run(context.Background(), cli.Env{
		Git: e.Git, Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb, Dir: dir,
		Getenv: func(k string) string { return getenv[k] },
	}, args)
	return cliResult{code: code, out: out.String(), err: errb.String()}
}

func preWriteInput(t *testing.T, path string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "Edit", "tool_input": map[string]any{"file_path": path},
	})
	require.NoError(t, err)
	return string(data)
}

func TestCLIBrokenConfig(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		hook bool
	}{
		{name: "check-write", args: []string{"check-write"}},
		{name: "check-commit", args: []string{"check-commit"}},
		{name: "check-commit merge", args: []string{"check-commit", "--merge"}},
		{name: "hook pre-write", args: []string{"hook", "pre-write"}, hook: true},
	}
	for _, tc := range tests {
		setup := func(t *testing.T) (*env, string, []string, string) {
			t.Helper()
			e := newEnv(t)
			wt := e.task(t, "a", registry.StateActive, "pkg/a")
			breakConfig(e)
			e.stage(t, wt, "pkg/a/x.go")
			file := filepath.Join(wt, "pkg", "a", "x.go")
			args, stdin := tc.args, ""
			if tc.name == "check-write" {
				args = append(append([]string(nil), args...), file)
			}
			if tc.hook {
				stdin = preWriteInput(t, file)
			}
			return e, wt, args, stdin
		}
		t.Run(tc.name+" denies", func(t *testing.T) {
			t.Parallel()
			e, wt, args, stdin := setup(t)
			r := e.cli(wt, stdin, nil, args...)
			assert.Contains(t, r.out+r.err, hook.EnvFailOpen)
			if tc.hook {
				assert.Equal(t, cli.ExitOK, r.code)
				assert.Contains(t, r.out, `"permissionDecision":"deny"`)
			} else {
				assert.Equal(t, cli.ExitDenied, r.code, r.err)
			}
		})
		t.Run(tc.name+" fails open on request", func(t *testing.T) {
			t.Parallel()
			e, wt, args, stdin := setup(t)
			r := e.cli(wt, stdin, map[string]string{hook.EnvFailOpen: "1"}, args...)
			assert.Equal(t, cli.ExitOK, r.code)
			assert.Empty(t, r.out)
			assert.True(t, strings.HasPrefix(r.err, "collab: warning: "), r.err)
		})
	}
}

func TestCLIConfigWarningsPrintOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wt := e.task(t, "a", registry.StateActive, "pkg/a")
	e.Write(".collab.yaml", cfgYAML+"surprise: 1\n")
	e.Commit("add unknown key", ".collab.yaml")
	file := filepath.Join(wt, "pkg", "a", "x.go")
	for _, args := range [][]string{{"check-write", file}, {"hook", "pre-write"}} {
		r := e.cli(wt, preWriteInput(t, file), nil, args...)
		assert.Equal(t, cli.ExitOK, r.code, r.err)
		assert.Empty(t, r.out)
		assert.Equal(t, 1, strings.Count(r.err, "surprise"), r.err)
	}
	r := e.cli(wt, preWriteInput(t, filepath.Join(wt, "other.go")), nil, "hook", "pre-write")
	assert.Contains(t, r.out, `"permissionDecision":"deny"`)
	assert.NotContains(t, r.out, "surprise", "warnings stay out of the JSON payload")
	assert.Contains(t, r.err, "surprise")
}
