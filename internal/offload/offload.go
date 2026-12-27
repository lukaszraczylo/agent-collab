// Package offload decides which accounts can take work from a repository.
package offload

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

const (
	// defaultAccount is the name claude-switcher reserves for the main configuration directory.
	defaultAccount   = "default"
	defaultConfigDir = ".claude"
	accountDirPrefix = ".claude-"
	// switcherConfigEnv is the override claude-switcher reads.
	switcherConfigEnv = "CLAUDE_SWITCHER_CONFIG"
	homeEnv           = "HOME"
)

var (
	// ErrList means the lists cannot be applied, so nothing can be offloaded.
	ErrList = errors.New("cannot apply the offload list")
	// ErrNotAllowed means the lists exclude the account.
	ErrNotAllowed = errors.New("this account is not allowed to take work from this repository")
)

// List is the decision for one repository. The zero value allows every account.
type List struct {
	allowed    []string // used when restricted
	banned     []string // accounts whose own directories do not hold the repository
	restricted bool     // a rule names the accounts
}

// Allows reports whether the account of configDir can take work.
func (l List) Allows(configDir string) bool {
	// A restricted list cannot tell which account an unknown directory is.
	if (l.restricted || len(l.banned) > 0) && !filepath.IsAbs(configDir) {
		return false
	}
	if holds(l.banned, configDir) {
		return false
	}
	return !l.restricted || holds(l.allowed, configDir)
}

// Filter returns the allowed entries of configDirs, in their order.
func (l List) Filter(configDirs []string) []string {
	return slices.DeleteFunc(slices.Clone(configDirs), func(d string) bool { return !l.Allows(d) })
}

// holds reports whether dirs names the directory dir, in any spelling.
func holds(dirs []string, dir string) bool {
	dir = filepath.Clean(dir)
	info, statErr := os.Stat(dir)
	return slices.ContainsFunc(dirs, func(d string) bool {
		if d == dir {
			return true
		}
		other, err := os.Stat(d)
		return statErr == nil && err == nil && os.SameFile(info, other)
	})
}

// Path returns the file of the allow list. It is outside every repository, so no task branch
// can widen it.
func Path(home string) string {
	return filepath.Join(home, ".config", "collab", "offload.yaml")
}

// userFile is the allow list of the user.
type userFile struct {
	Rules []rule `yaml:"rules"`
	// Unconfined names accounts that can work outside their claude-switcher paths.
	Unconfined []string `yaml:"unconfined"`
}

type rule struct {
	Path     string   `yaml:"path"`
	Accounts []string `yaml:"accounts"`
}

// switcherFile mirrors the claude-switcher config. Every key is listed, so that a renamed
// "paths" key is an error and does not silently lift a ban.
type switcherFile struct {
	Accounts  map[string]account `yaml:"accounts"`
	ClaudeBin any                `yaml:"claude_bin"`
	Main      any                `yaml:"main"`
}

type account struct {
	Settings any      `yaml:"settings"`
	Env      any      `yaml:"env"`
	Exclude  any      `yaml:"exclude"`
	Dir      string   `yaml:"dir"`
	Paths    []string `yaml:"paths"`
}

// Load returns the decision for the repository at repo, its main checkout.
//
// An account with paths in the claude-switcher config can work only in those directories,
// unless the allow list names it as unconfined. The allow list can restrict a repository
// further: the deepest rule for repo or a parent of it names the accounts.
func Load(getenv func(string) string, repo string) (List, error) {
	home := getenv(homeEnv)
	if !filepath.IsAbs(home) {
		return List{}, fmt.Errorf("%w: the home directory %q is not absolute", ErrList, home)
	}
	at, err := ancestors(repo)
	if err != nil {
		return List{}, fmt.Errorf("%w: repository: %w", ErrList, err)
	}
	switcher := getenv(switcherConfigEnv)
	if switcher == "" {
		switcher = filepath.Join(home, ".config", "claude-switcher", "config.yaml")
	}
	var accounts switcherFile
	haveSwitcher, err := read(switcher, &accounts)
	if err == nil && !haveSwitcher && getenv(switcherConfigEnv) != "" {
		err = fs.ErrNotExist
	}
	if err != nil {
		return List{}, fmt.Errorf("%w: %s: %w", ErrList, switcher, err)
	}
	var user userFile
	found, err := read(Path(home), &user)
	if err == nil && found && user.Rules == nil && user.Unconfined == nil {
		// A truncated file must not lift every restriction.
		err = errors.New("no rules")
	}
	var list List
	if err == nil {
		list, err = decide(accounts, user, home, at)
	}
	if err != nil {
		return List{}, fmt.Errorf("%w: %s: %w", ErrList, Path(home), err)
	}
	return list, nil
}

// decide applies both files to the repository whose directory chain is at.
func decide(switcher switcherFile, user userFile, home string, at []fs.FileInfo) (List, error) {
	var list List
	dirOf := func(name string) (string, error) {
		if name == defaultAccount {
			return filepath.Join(home, defaultConfigDir), nil
		}
		a, ok := switcher.Accounts[name]
		if !ok {
			return "", fmt.Errorf("claude-switcher has no account %q", name)
		}
		if a.Dir == "" {
			return filepath.Join(home, accountDirPrefix+name), nil
		}
		return absolute(home, a.Dir)
	}
	for _, name := range user.Unconfined {
		if _, err := dirOf(name); err != nil {
			return list, err
		}
	}
	for name, a := range switcher.Accounts {
		if len(a.Paths) == 0 || slices.Contains(user.Unconfined, name) {
			continue
		}
		inside := false
		for _, p := range a.Paths {
			depth, err := depthOf(home, p, at)
			if err != nil {
				return list, fmt.Errorf("account %q: %w", name, err)
			}
			inside = inside || depth >= 0
		}
		if inside {
			continue
		}
		dir, err := dirOf(name)
		if err != nil {
			return list, fmt.Errorf("account %q: %w", name, err)
		}
		list.banned = append(list.banned, dir)
	}
	nearest, chosen, err := nearestRule(user.Rules, home, at)
	if err != nil || nearest < 0 {
		return list, err
	}
	list.restricted = true
	for _, name := range chosen {
		dir, err := dirOf(name)
		if err != nil {
			return list, err
		}
		list.allowed = append(list.allowed, dir)
	}
	return list, nil
}

// nearestRule returns the accounts of the rule closest to the repository, and its depth,
// which is -1 when no rule covers it.
func nearestRule(rules []rule, home string, at []fs.FileInfo) (int, []string, error) {
	best, seen := -1, map[int]bool{}
	var names []string
	for i, r := range rules {
		if r.Accounts == nil {
			return -1, nil, fmt.Errorf("rule %d has no accounts; write [] to allow none", i+1)
		}
		depth, err := depthOf(home, r.Path, at)
		if err != nil {
			return -1, nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		if depth < 0 {
			continue
		}
		if seen[depth] {
			return -1, nil, fmt.Errorf("rule %d: a second rule for %q", i+1, r.Path)
		}
		seen[depth] = true
		if best < 0 || depth < best {
			best, names = depth, r.Accounts
		}
	}
	return best, names, nil
}

// depthOf returns how many levels above the repository path is, or -1 when it does not hold
// the repository. It compares files, not strings, so that a link or another letter case cannot
// step around a restriction.
func depthOf(home, path string, at []fs.FileInfo) (int, error) {
	abs, err := absolute(home, path)
	if err != nil {
		return -1, err
	}
	info, err := os.Stat(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return -1, nil
	}
	if err != nil {
		return -1, err
	}
	return slices.IndexFunc(at, func(dir fs.FileInfo) bool { return os.SameFile(dir, info) }), nil
}

// ancestors returns repo and each directory above it, links resolved.
func ancestors(repo string) ([]fs.FileInfo, error) {
	if !filepath.IsAbs(repo) {
		return nil, fmt.Errorf("the path %q is not absolute", repo)
	}
	dir, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return nil, err
	}
	var chain []fs.FileInfo
	for {
		info, err := os.Stat(dir)
		if err != nil {
			return nil, err
		}
		chain = append(chain, info)
		parent := filepath.Dir(dir)
		if parent == dir {
			return chain, nil
		}
		dir = parent
	}
}

// absolute expands a leading "~" and refuses a relative path.
func absolute(home, path string) (string, error) {
	if rest, ok := strings.CutPrefix(path, "~"); ok && (rest == "" || rest[0] == filepath.Separator) {
		return filepath.Join(home, rest), nil
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("the path %q is not absolute", path)
	}
	return filepath.Clean(path), nil
}

// read parses one YAML document with only known keys. A missing file is not an error, but a
// file without a document is one, because a truncated file must not lift a restriction.
func read(path string, out any) (bool, error) {
	// Lstat tells a missing file from a dangling link, which must not read as "no file".
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	data, err := os.ReadFile(path) // #nosec G304,G703 -- a config file the user names
	if err != nil {
		return false, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	switch err := dec.Decode(out); {
	case errors.Is(err, io.EOF):
		return false, errors.New("the file is empty")
	case err != nil:
		return false, err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return false, errors.New("more than one document")
	}
	return true, nil
}
