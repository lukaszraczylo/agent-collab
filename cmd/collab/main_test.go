package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

const (
	// runMainEnv makes the test binary act as collab, so a test can signal a real process.
	runMainEnv = "COLLAB_TEST_RUN_MAIN"
	// deadline only ends a hung test, so it allows for a machine that runs other suites.
	deadline = 2 * time.Minute
	poll     = 20 * time.Millisecond
	// pipeFill is more than a pipe buffers, so a write of it returns only when the child reads.
	pipeFill = 512 << 10
)

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) != "" {
		os.Exit(run())
	}
	os.Exit(m.Run())
}

// collabCmd is a collab process in dir with the git environment of repo.
func collabCmd(t *testing.T, repo *testrepo.Repo, dir string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...) // #nosec G204 G702 -- the test binary itself
	cmd.Dir = dir
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "CLAUDE") })
	cmd.Env = append(append(env, repo.Env...), runMainEnv+"=1", "DO_NOT_TRACK=1", "HOME="+t.TempDir())
	// A failed test must not leave a process that writes into the directories it removes.
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	return cmd
}

func mustCollab(t *testing.T, repo *testrepo.Repo, dir string, args ...string) string {
	t.Helper()
	out, err := collabCmd(t, repo, dir, args...).Output()
	require.NoError(t, err, "collab %v", args)
	return strings.TrimSpace(string(out))
}

// queued returns a repository with one submitted task and its worktree.
func queued(t *testing.T, gates ...string) (repo *testrepo.Repo, worktree string) {
	t.Helper()
	repo = testrepo.New(t)
	cfg := "base: main\ngates:\n"
	for _, g := range gates {
		cfg += "  - '" + g + "'\n"
	}
	repo.Write(".collab.yaml", cfg)
	repo.Commit("config", ".collab.yaml")
	worktree = mustCollab(t, repo, repo.Dir, "start", "one", "--scope", "pkg")
	require.NoError(t, os.MkdirAll(filepath.Join(worktree, "pkg"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(worktree, "pkg", "x.txt"), []byte("x\n"), 0o600))
	repo.RunIn(worktree, "add", "pkg/x.txt")
	repo.RunIn(worktree, "commit", "-m", "work")
	return repo, worktree
}

// announce is a gate that writes its process group to path and then hangs.
func announce(path string) string {
	return "echo $$ > " + path + ".tmp && mv " + path + ".tmp " + path + "; sleep 60"
}

// gateGroup waits for an announce gate and returns its process group, which the cleanup kills.
func gateGroup(t *testing.T, path string) (group int) {
	t.Helper()
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(path) // #nosec G304 -- written by the gate of this test
		if err != nil {
			return false
		}
		group, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil
	}, deadline, poll, "the gate did not start")
	t.Cleanup(func() { _ = syscall.Kill(-group, syscall.SIGKILL) })
	return group
}

func assertGateGone(t *testing.T, group int) {
	t.Helper()
	assert.Eventually(t, func() bool { return errors.Is(syscall.Kill(-group, 0), syscall.ESRCH) },
		time.Second, poll, "the gate outlived collab")
}

// exited waits for a started command and fails the test when it does not end.
func exited(t *testing.T, cmd *exec.Cmd) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(deadline):
		_ = cmd.Process.Kill()
		t.Fatal("collab did not exit")
		return nil
	}
}

func TestSignalLeavesNoGate(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"verify", "land"} {
		for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
			t.Run(command+" "+sig.String(), func(t *testing.T) {
				t.Parallel()
				if signal.Ignored(sig) {
					t.Skip("the signal is ignored, as under nohup, and collab keeps it ignored")
				}
				pidFile := filepath.Join(t.TempDir(), "gate.pid")
				repo, worktree := queued(t, announce(pidFile))
				dir, args := worktree, []string{"verify"}
				if command == "land" {
					mustCollab(t, repo, worktree, "submit")
					dir, args = repo.Dir, []string{"land"}
				}
				tip := repo.Run("rev-parse", "main")
				cmd := collabCmd(t, repo, dir, args...)
				require.NoError(t, cmd.Start())
				group := gateGroup(t, pidFile)

				require.NoError(t, cmd.Process.Signal(sig))
				require.Error(t, exited(t, cmd))

				assertGateGone(t, group)
				assert.Equal(t, tip, repo.Run("rev-parse", "main"))
			})
		}
	}
}

// nohup starts a command with SIGHUP ignored.
func TestIgnoredHangupStaysIgnored(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pidFile, release, done := filepath.Join(dir, "gate.pid"), filepath.Join(dir, "release"), filepath.Join(dir, "done")
	repo, worktree := queued(t, "echo $$ > "+pidFile+".tmp && mv "+pidFile+".tmp "+pidFile+
		"; while [ ! -e "+release+" ]; do sleep 0.05; done; touch "+done)
	cmd := collabCmd(t, repo, worktree, "verify")
	cmd.Path, cmd.Args = "/bin/sh", append([]string{"sh", "-c", `trap '' HUP; exec "$0" "$@"`}, cmd.Args...)
	require.NoError(t, cmd.Start())
	gateGroup(t, pidFile)

	require.NoError(t, cmd.Process.Signal(syscall.SIGHUP))
	// A caught signal must have time to stop the gate before the gate can end.
	time.Sleep(10 * poll)
	require.NoError(t, os.WriteFile(release, nil, 0o600))

	require.NoError(t, exited(t, cmd))
	assert.FileExists(t, done)
}

// A closed pipe is what `collab land 2>&1 | head -n1` leaves behind.
func TestLandWithAClosedPipeCleansUp(t *testing.T) {
	t.Parallel()
	repo, worktree := queued(t, "true", "test -f pkg/x.txt")
	mustCollab(t, repo, worktree, "submit")
	tip := repo.Run("rev-parse", "main")
	r, w, err := os.Pipe()
	require.NoError(t, err)
	require.NoError(t, r.Close())
	cmd := collabCmd(t, repo, repo.Dir, "land")
	cmd.Stdout, cmd.Stderr = w, w
	require.NoError(t, cmd.Start())
	require.NoError(t, w.Close())

	require.NoError(t, exited(t, cmd))

	assert.NotEqual(t, tip, repo.Run("rev-parse", "main"))
	assert.NoFileExists(t, filepath.Join(repo.Dir, ".git", "collab", "landing.json"))
	assert.Len(t, strings.Split(repo.Run("worktree", "list"), "\n"), 1, "the land tree is gone")
}

func TestRepeatedSignalDoesNotCutTheCleanupShort(t *testing.T) {
	t.Parallel()
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()
			if signal.Ignored(sig) {
				t.Skip("the signal is ignored, as under nohup, and collab keeps it ignored")
			}
			pidFile := filepath.Join(t.TempDir(), "gate.pid")
			repo, worktree := queued(t, `trap "" TERM HUP; `+announce(pidFile))
			mustCollab(t, repo, worktree, "submit")
			cmd := collabCmd(t, repo, repo.Dir, "land")
			require.NoError(t, cmd.Start())
			group := gateGroup(t, pidFile)

			require.NoError(t, cmd.Process.Signal(sig))
			// The handlers are reset after the first signal, and the second must arrive after that.
			time.Sleep(10 * poll)
			require.NoError(t, cmd.Process.Signal(sig))
			require.Error(t, exited(t, cmd))

			assertGateGone(t, group)
			assert.NoFileExists(t, filepath.Join(repo.Dir, ".git", "collab", "landing.json"))
			assert.Len(t, strings.Split(repo.Run("worktree", "list"), "\n"), 2, "only the checkout and the task worktree stay")
		})
	}
}

func TestOneSignalEndsAStdinRead(t *testing.T) {
	t.Parallel()
	commands := [][]string{
		{"hook", "pre-write"},
		{"hook", "pre-worktree"},
		{"hook", "prompt"},
		{"handoff", "one", "--scope", "pkg", "--brief", "-"},
		{"statusline"},
	}
	for _, args := range commands {
		for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
			t.Run(strings.Join(args, " ")+" "+sig.String(), func(t *testing.T) {
				t.Parallel()
				if signal.Ignored(sig) {
					t.Skip("the signal is ignored, as under nohup, and collab keeps it ignored")
				}
				repo, _ := queued(t, "true")
				cmd := collabCmd(t, repo, repo.Dir, args...)
				stdin, err := cmd.StdinPipe()
				require.NoError(t, err)
				require.NoError(t, cmd.Start())
				// The write returns once the command reads, so its signal handling is in place.
				_, err = io.WriteString(stdin, strings.Repeat(" ", pipeFill))
				require.NoError(t, err)

				require.NoError(t, cmd.Process.Signal(sig))

				// Stdin stays open, so only the signal can end the read.
				_ = exited(t, cmd)
			})
		}
	}
}

// A read of a named brief file does not watch the signals, so only a second one ends it.
func TestSecondInterruptKills(t *testing.T) {
	t.Parallel()
	repo, _ := queued(t, "true")
	fifo := filepath.Join(t.TempDir(), "brief")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	cmd := collabCmd(t, repo, repo.Dir, "handoff", "one", "--brief", fifo)
	require.NoError(t, cmd.Start())
	opened := make(chan *os.File, 1)
	go func() {
		// The open returns once the command opens the other end.
		w, err := os.OpenFile(fifo, os.O_WRONLY, 0) // #nosec G304 -- made by this test
		if err == nil {
			opened <- w
		}
	}()
	select {
	case w := <-opened:
		t.Cleanup(func() { _ = w.Close() })
	case <-time.After(deadline):
		t.Fatal("collab did not open the brief")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	require.NoError(t, cmd.Process.Signal(os.Interrupt))
	// A signal that arrives before the handler is reset is dropped, so send until the process ends.
	again := time.NewTicker(10 * poll)
	defer again.Stop()
	limit := time.After(deadline)
	for {
		select {
		case err := <-done:
			assert.Error(t, err, "the signal must end the process")
			return
		case <-again.C:
			_ = cmd.Process.Signal(os.Interrupt)
		case <-limit:
			t.Fatal("a second interrupt did not end the read")
		}
	}
}
