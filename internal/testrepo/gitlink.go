package testrepo

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	gitlinkMode = "160000"
	shaLen      = 40
)

// LinkSHA is a commit id for a gitlink, which need not exist in the repository.
func LinkSHA(digit string) string { return strings.Repeat(digit, shaLen) }

// HiddenSubmodule commits a gitlink at path that .gitmodules tells git diff to ignore.
func (r *Repo) HiddenSubmodule(path, sha string) {
	r.t.Helper()
	r.Write(".gitmodules", fmt.Sprintf("[submodule %q]\n\tpath = %s\n\turl = ./%s\n\tignore = all\n", path, path, path))
	r.Run("add", "--", ".gitmodules")
	r.StageGitlink(r.Dir, path, sha)
	r.Run("commit", "-m", "add submodule "+path)
}

// StageGitlink stages path in the checkout dir as a gitlink to sha, with the empty directory
// of a submodule that is not initialised.
func (r *Repo) StageGitlink(dir, path, sha string) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, path), dirMode); err != nil {
		r.t.Fatalf("mkdir for %s: %v", path, err)
	}
	r.RunIn(dir, "update-index", "--add", "--cacheinfo", gitlinkMode+","+sha+","+path)
}
