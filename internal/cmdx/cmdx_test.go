package cmdx_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
)

func TestShRun(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		command string
		output  string
		env     []string
		code    int
	}{
		{name: "good: output and zero exit", command: "printf hello", output: "hello"},
		{name: "good: env reaches the command", command: `printf "$COLLAB_X"`, env: []string{"COLLAB_X=1"}, output: "1"},
		{name: "good: stderr is captured", command: "printf oops >&2", output: "oops"},
		{name: "bad: non-zero exit is a result", command: "printf no; exit 3", output: "no", code: 3},
		{name: "edge: unknown command", command: "collab-no-such-command-xyz 2>/dev/null", code: 127},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res, err := cmdx.Sh{Env: tt.env}.Run(context.Background(), t.TempDir(), tt.command)
			require.NoError(t, err)
			assert.Equal(t, tt.output, res.Output)
			assert.Equal(t, tt.code, res.Code)
		})
	}
}

func TestShRunInDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	res, err := cmdx.Sh{}.Run(context.Background(), dir, "touch marker && ls")
	require.NoError(t, err)
	assert.Equal(t, "marker\n", res.Output)
}

func TestShRunMissingDir(t *testing.T) {
	t.Parallel()
	_, err := cmdx.Sh{}.Run(context.Background(), t.TempDir()+"/absent", "true")
	require.Error(t, err)
}

func TestShRunInterrupted(t *testing.T) {
	t.Parallel()
	t.Run("bad cancelled context is an error", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(100 * time.Millisecond)
			cancel()
		}()
		res, err := cmdx.Sh{}.Run(ctx, t.TempDir(), "printf partial; sleep 30")
		require.ErrorIs(t, err, context.Canceled)
		assert.NotEqual(t, 0, res.Code)
	})
	t.Run("bad context cancelled before the start is an error", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		res, err := cmdx.Sh{}.Run(ctx, t.TempDir(), "true")
		require.ErrorIs(t, err, context.Canceled)
		assert.NotEqual(t, 0, res.Code)
	})
	t.Run("bad expired deadline is an error", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := cmdx.Sh{}.Run(ctx, t.TempDir(), "sleep 30")
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
	t.Run("bad shell killed by a signal is an error", func(t *testing.T) {
		t.Parallel()
		_, err := cmdx.Sh{}.Run(context.Background(), t.TempDir(), "kill -9 $$")
		require.ErrorContains(t, err, "signal")
	})
	t.Run("good a child that dies of a signal is a plain exit code", func(t *testing.T) {
		t.Parallel()
		res, err := cmdx.Sh{}.Run(context.Background(), t.TempDir(), "sh -c 'kill -9 $$'; exit $?")
		require.NoError(t, err)
		assert.Equal(t, 137, res.Code)
	})
}

func TestShRunCancelKillsChildren(t *testing.T) {
	t.Parallel()
	const deadline = 5 * time.Second
	root, rootErr := os.OpenRoot(t.TempDir())
	require.NoError(t, rootErr)
	t.Cleanup(func() { _ = root.Close() })
	pidFile := filepath.Join(root.Name(), "child.pid")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	go func() {
		defer cancel()
		for end := time.Now().Add(deadline); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if b, err := root.ReadFile("child.pid"); err == nil && strings.HasSuffix(string(b), "\n") {
				return
			}
		}
	}()
	_, err := cmdx.Sh{Env: []string{"PIDFILE=" + pidFile}}.Run(ctx, t.TempDir(), `sleep 30 & echo $! > "$PIDFILE.tmp" && mv "$PIDFILE.tmp" "$PIDFILE"; wait`)
	require.ErrorIs(t, err, context.Canceled)

	b, readErr := root.ReadFile("child.pid")
	require.NoError(t, readErr)
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(b)))
	require.NoError(t, convErr)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	require.Eventually(t, func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	}, deadline, 20*time.Millisecond, "child %d still running after Run returned", pid)
}

func TestShRunTee(t *testing.T) {
	t.Parallel()
	t.Run("good: output reaches the writer and the result", func(t *testing.T) {
		t.Parallel()
		var sink strings.Builder
		res, err := cmdx.Sh{}.RunTee(context.Background(), t.TempDir(), "printf out; printf err >&2; exit 2", &sink)
		require.NoError(t, err)
		assert.Equal(t, 2, res.Code)
		assert.Equal(t, res.Output, sink.String())
		assert.Contains(t, res.Output, "out")
		assert.Contains(t, res.Output, "err")
	})
	t.Run("good: the writer sees output before the command ends", func(t *testing.T) {
		t.Parallel()
		flag := filepath.Join(t.TempDir(), "seen")
		w := &flagWriter{path: flag}
		cmd := "printf first; i=0; while [ ! -f " + flag + " ] && [ $i -lt 100 ]; do sleep 0.05; i=$((i+1)); done; [ -f " + flag + " ]"
		res, err := cmdx.Sh{}.RunTee(context.Background(), t.TempDir(), cmd, w)
		require.NoError(t, err)
		assert.Equal(t, 0, res.Code, "the writer did not see output while the command ran")
	})
	t.Run("edge: nil writer behaves as Run", func(t *testing.T) {
		t.Parallel()
		res, err := cmdx.Sh{}.RunTee(context.Background(), t.TempDir(), "printf hi", nil)
		require.NoError(t, err)
		assert.Equal(t, "hi", res.Output)
	})
}

// flagWriter creates a file when it receives its first bytes.
type flagWriter struct{ path string }

func (f *flagWriter) Write(p []byte) (int, error) {
	if err := os.WriteFile(f.path, p, 0o600); err != nil {
		return 0, err
	}
	return len(p), nil
}

type stubRunner struct{}

func (stubRunner) Run(context.Context, string, string) (cmdx.Result, error) {
	return cmdx.Result{}, nil
}

func TestWithEnv(t *testing.T) {
	t.Parallel()
	tests := []struct {
		base   cmdx.Runner
		name   string
		script string
		want   string
		extra  []string
	}{
		{name: "good: adds to the base env", base: cmdx.Sh{Env: []string{"A=1"}}, extra: []string{"B=2"}, script: `printf "$A$B"`, want: "12"},
		{name: "good: later value wins", base: cmdx.Sh{Env: []string{"A=1"}}, extra: []string{"A=9"}, script: `printf "$A"`, want: "9"},
		{name: "edge: no extra", base: cmdx.Sh{Env: []string{"A=1"}}, script: `printf "$A"`, want: "1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := cmdx.WithEnv(tt.base, tt.extra)
			res, err := r.Run(context.Background(), t.TempDir(), tt.script)
			require.NoError(t, err)
			assert.Equal(t, tt.want, res.Output)
			_, isTee := r.(cmdx.Tee)
			assert.True(t, isTee, "a copy of Sh still tees")
		})
	}
}

func TestWithEnvDoesNotMutateTheBase(t *testing.T) {
	t.Parallel()
	base := cmdx.Sh{Env: make([]string, 1, 8)}
	base.Env[0] = "A=1"
	_ = cmdx.WithEnv(base, []string{"B=2"})
	_ = cmdx.WithEnv(base, []string{"C=3"})
	assert.Equal(t, []string{"A=1"}, base.Env)
	res, err := base.Run(context.Background(), t.TempDir(), `printf "$B$C"`)
	require.NoError(t, err)
	assert.Empty(t, res.Output)
}

func TestWithEnvKeepsForeignRunner(t *testing.T) {
	t.Parallel()
	var r cmdx.Runner = stubRunner{}
	assert.Equal(t, r, cmdx.WithEnv(r, []string{"A=1"}))
}

func TestWithEnvPointerSh(t *testing.T) {
	t.Parallel()
	var base cmdx.Runner = &cmdx.Sh{Env: []string{"A=1"}}
	r := cmdx.WithEnv(base, []string{"B=2"})
	res, err := r.Run(context.Background(), t.TempDir(), `printf "$A$B"`)
	require.NoError(t, err)
	assert.Equal(t, "12", res.Output, "a pointer Sh takes the extra env too")
}

type envStub struct {
	stubRunner
	got []string
}

func (e envStub) WithEnv(extra []string) cmdx.Runner { e.got = extra; return e }

func TestWithEnvUsesOptionalInterface(t *testing.T) {
	t.Parallel()
	r := cmdx.WithEnv(envStub{}, []string{"A=1"})
	stub, ok := r.(envStub)
	require.True(t, ok)
	assert.Equal(t, []string{"A=1"}, stub.got)
}

// A passing command that leaves a child holding the output pipe is a pass, and the child runs on.
func TestShRunPassWithLingeringChild(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	res, err := cmdx.Sh{}.Run(context.Background(), dir, `sleep 30 & echo $! > pid; echo ok`)

	require.NoError(t, err)
	assert.Equal(t, cmdx.Result{Output: "ok\n"}, res)
	b, err := os.ReadFile(filepath.Join(dir, "pid")) // #nosec G304 -- path under the test dir
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	require.NoError(t, err)
	assert.NoError(t, syscall.Kill(pid, syscall.SIGKILL), "the child is left running")
}

func TestShRunSignalKillsChildren(t *testing.T) {
	t.Parallel()
	const deadline = 5 * time.Second
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })

	_, err = cmdx.Sh{}.Run(context.Background(), dir, "sleep 30 & echo $! > child.pid; kill -9 $$")
	require.ErrorContains(t, err, "signal")

	b, err := root.ReadFile("child.pid")
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	require.Eventually(t, func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	}, deadline, 20*time.Millisecond, "child %d still running after Run returned", pid)
}
