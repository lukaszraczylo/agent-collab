package testrepo

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

// templateEntry is one file or directory of the initial repository.
type templateEntry struct {
	rel  string
	data []byte
	mode fs.FileMode
}

// template is the repository New starts from, held in memory so that no temp directory outlives it.
var template = sync.OnceValues(buildTemplate)

func buildTemplate() (entries []templateEntry, err error) {
	root, err := os.MkdirTemp("", "testrepo")
	if err != nil {
		return nil, err
	}
	defer func() {
		if rmErr := os.RemoveAll(root); err == nil {
			err = rmErr
		}
	}()
	dir, home := filepath.Join(root, "repo"), filepath.Join(root, "home")
	for _, d := range []string{dir, home} {
		if err := os.Mkdir(d, dirMode); err != nil {
			return nil, err
		}
	}
	git := gitx.Exec{Env: hermeticEnv(home)}
	run := func(args ...string) error {
		_, err := git.Run(context.Background(), dir, args...)
		return err
	}
	if err := run("init", "-b", "main"); err != nil {
		return nil, err
	}
	// Auto maintenance starts one more git process after each commit.
	if err := run("config", "maintenance.auto", "false"); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, initialFile), []byte("initial\n"), fileMode); err != nil {
		return nil, err
	}
	if err := run("add", "--", initialFile); err != nil {
		return nil, err
	}
	if err := run("commit", "-m", "initial"); err != nil {
		return nil, err
	}
	return readTree(dir)
}

// readTree lists dir without the sample hooks, each directory before its content.
func readTree(dir string) ([]templateEntry, error) {
	var entries []templateEntry
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir || strings.HasSuffix(path, ".sample") {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		entry := templateEntry{rel: rel, mode: info.Mode()}
		if !d.IsDir() {
			if entry.data, err = os.ReadFile(path); err != nil { // #nosec G304 G122 -- the template this package made
				return err
			}
		}
		entries = append(entries, entry)
		return nil
	})
	return entries, err
}

// copyTemplate writes the initial repository into r.Dir.
func (r *Repo) copyTemplate() {
	r.t.Helper()
	entries, err := template()
	if err != nil {
		r.t.Fatalf("build template repository: %v", err)
	}
	for _, e := range entries {
		path := filepath.Join(r.Dir, e.rel)
		if e.mode.IsDir() {
			err = os.Mkdir(path, e.mode.Perm())
		} else {
			err = os.WriteFile(path, e.data, e.mode.Perm())
		}
		if err != nil {
			r.t.Fatalf("copy template: %v", err)
		}
	}
	// The index holds the file times and inodes of the template.
	r.Run("update-index", "--refresh")
}
