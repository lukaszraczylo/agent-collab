// Package testrepo builds hermetic git fixture repositories for tests.
package testrepo

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

const (
	fixedDate   = "2026-01-01T00:00:00Z"
	fixedName   = "Collab Test"
	fixedEmail  = "collab@example.invalid"
	initialFile = "README.md"
	dirMode     = 0o750
	fileMode    = 0o600
)

// Repo is a fixture repository whose git environment ignores the machine config.
type Repo struct {
	t   testing.TB
	Git gitx.Runner
	Dir string
	Env []string
}

// New creates a repository on branch main with one initial commit.
func New(t testing.TB) *Repo {
	t.Helper()
	dir := tempDir(t)
	env := hermeticEnv(tempDir(t))
	r := &Repo{t: t, Dir: dir, Env: env, Git: gitx.Exec{Env: env}}
	r.Run("init", "-b", "main")
	r.Write(initialFile, "initial\n")
	r.Commit("initial", initialFile)
	return r
}

// Write creates or replaces rel under the repository, making parent directories.
func (r *Repo) Write(rel, content string) {
	r.t.Helper()
	full := filepath.Join(r.Dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), dirMode); err != nil {
		r.t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(full, []byte(content), fileMode); err != nil {
		r.t.Fatalf("write %s: %v", rel, err)
	}
}

// Commit stages exactly paths, commits them and returns the new HEAD sha.
func (r *Repo) Commit(msg string, paths ...string) string {
	r.t.Helper()
	r.Run(append([]string{"add", "-A", "--"}, paths...)...)
	r.Run("commit", "-m", msg)
	return r.Run("rev-parse", "HEAD")
}

// Run runs git in the repository directory and fails the test on error.
func (r *Repo) Run(args ...string) string {
	r.t.Helper()
	return r.RunIn(r.Dir, args...)
}

// RunIn runs git in dir and fails the test on error.
func (r *Repo) RunIn(dir string, args ...string) string {
	r.t.Helper()
	out, err := r.Git.Run(context.Background(), dir, args...)
	if err != nil {
		r.t.Fatalf("git %v in %s: %v", args, dir, err)
	}
	return out
}

func hermeticEnv(home string) []string {
	return []string{
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		// Settings passed by an outer git command would override the fixture config.
		"GIT_CONFIG_PARAMETERS=",
		"GIT_CONFIG_COUNT=0",
		"GIT_TERMINAL_PROMPT=0",
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"GIT_AUTHOR_NAME=" + fixedName,
		"GIT_AUTHOR_EMAIL=" + fixedEmail,
		"GIT_AUTHOR_DATE=" + fixedDate,
		"GIT_COMMITTER_NAME=" + fixedName,
		"GIT_COMMITTER_EMAIL=" + fixedEmail,
		"GIT_COMMITTER_DATE=" + fixedDate,
	}
}

// tempDir returns a symlink-resolved temp dir; macOS /var is a link to /private/var.
func tempDir(t testing.TB) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp dir: %v", err)
	}
	return dir
}
