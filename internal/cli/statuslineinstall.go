package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"syscall"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
)

const (
	subInstall = "install"

	statusLineKey     = "statusLine"
	statusLineCommand = "collab statusline"
	statusLineRefresh = 5 // seconds

	claudeDir         = ".claude"
	globalSettings    = "settings.json"
	localSettings     = "settings.local.json"
	settingsDirMode   = 0o750
	settingsMode      = 0o600
	settingsTmpSuffix = ".*.tmp"
	// maxSettingsLinks matches the symlink limit of filepath.EvalSymlinks.
	maxSettingsLinks = 255
)

var errNoMainCheckout = errors.New("no main checkout")

type statusLineEntry struct {
	Type            string `json:"type"`
	Command         string `json:"command"`
	RefreshInterval int    `json:"refreshInterval"`
}

// statuslineInstall adds the status line to the settings of the repository, or with --global to those of the account.
func (a *app) statuslineInstall(ctx context.Context, args []string) int {
	flags := a.newFlags("statusline")
	global := flags.Bool("global", false, "install for all repositories of this account")
	force := flags.Bool("force", false, "replace another status line")
	pos, code, ok := parse(flags, args)
	if !ok {
		return code
	}
	if len(pos) > 0 {
		return a.usageError("statusline install takes no argument")
	}
	path, err := a.statuslinePath(ctx, *global)
	if err != nil {
		return a.fail(err)
	}
	if !*global && !*force {
		if err := a.checkHidden(path); err != nil {
			return a.fail(err)
		}
	}
	changed, err := installStatusLine(path, *force)
	if err != nil {
		return a.fail(err)
	}
	if !changed {
		a.printf(a.env.Stdout, "unchanged %s\n", path)
		return ExitOK
	}
	a.printf(a.env.Stdout, "%s\n", path)
	return ExitOK
}

func (a *app) statuslinePath(ctx context.Context, global bool) (string, error) {
	if global {
		return a.accountSettingsPath()
	}
	path, err := a.localSettingsPath(ctx)
	if errors.Is(err, errNoMainCheckout) {
		return "", fmt.Errorf("%w: use --global", err)
	}
	return path, err
}

// accountSettingsPath returns the settings file of the Claude Code account.
func (a *app) accountSettingsPath() (string, error) {
	dir := peers.ConfigDir(a.env.Getenv)
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("config dir %q is not absolute: set HOME or CLAUDE_CONFIG_DIR", dir)
	}
	return filepath.Join(dir, globalSettings), nil
}

// localSettingsPath returns the local settings file of the main checkout.
func (a *app) localSettingsPath(ctx context.Context) (string, error) {
	repo, err := gitx.Discover(ctx, a.env.Git, a.env.Dir)
	if err != nil {
		return "", fmt.Errorf("locate repository: %w", err)
	}
	if repo.Bare || filepath.Base(repo.CommonDir) != gitDirName {
		return "", fmt.Errorf("%s has %w", repo.CommonDir, errNoMainCheckout)
	}
	return filepath.Join(filepath.Dir(repo.CommonDir), claudeDir, localSettings), nil
}

// checkHidden refuses to hide a foreign status line of the settings that the local file at path
// overrides. A local file that already has a status line hides nothing new.
func (a *app) checkHidden(path string) error {
	own, err := hasStatusLine(path)
	if err != nil || own != "" {
		return err
	}
	others := []string{filepath.Join(filepath.Dir(path), globalSettings)}
	if dir := peers.ConfigDir(a.env.Getenv); filepath.IsAbs(dir) {
		others = append(others, filepath.Join(dir, globalSettings))
	}
	for _, other := range others {
		command, err := hasStatusLine(other)
		if err != nil {
			return err
		}
		if command != "" && command != statusLineCommand {
			return foreignStatusLine(other)
		}
	}
	return nil
}

// hasStatusLine returns the command of the status line in the settings file at path, "" when the
// file or the entry is absent. An entry of another shape has the command "?".
func hasStatusLine(path string) (string, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- a settings file of the repository or the account
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	var settings struct {
		StatusLine json.RawMessage `json:"statusLine"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return "", fmt.Errorf("parse %s: %w", path, err)
	}
	if len(settings.StatusLine) == 0 || string(settings.StatusLine) == "null" {
		return "", nil
	}
	var entry struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(settings.StatusLine, &entry) != nil || entry.Command == "" {
		return "?", nil
	}
	return entry.Command, nil
}

func foreignStatusLine(path string) error {
	return fmt.Errorf("%s has another %s: use --force to replace it", path, statusLineKey)
}

// settingsFile is a Claude Code settings file, read for a change.
type settingsFile struct {
	keys map[string]json.RawMessage
	// path is the name that the user knows; target is the file behind its links.
	path   string
	target string
	mode   fs.FileMode
}

// readSettingsFile reads the JSON object at path. A missing file is an empty object.
func readSettingsFile(path string) (settingsFile, error) {
	target, err := followLinks(path)
	if err != nil {
		return settingsFile{}, err
	}
	f := settingsFile{keys: map[string]json.RawMessage{}, path: path, target: target, mode: settingsMode}
	data, err := os.ReadFile(target) // #nosec G304 -- the settings file that the user asked to change
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return settingsFile{}, fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &f.keys); err != nil {
		return settingsFile{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if f.keys == nil {
		return settingsFile{}, fmt.Errorf("parse %s: not a JSON object", path)
	}
	info, err := os.Stat(target)
	if err != nil {
		return settingsFile{}, fmt.Errorf("read %s: %w", path, err)
	}
	f.mode = info.Mode().Perm()
	return f, nil
}

// write replaces the file with its keys and keeps its mode.
func (f settingsFile) write() error {
	var out bytes.Buffer
	if err := jsonEncoder(&out).Encode(f.keys); err != nil {
		return fmt.Errorf("encode %s: %w", f.path, err)
	}
	return replaceFile(f.target, out.Bytes(), f.mode)
}

// jsonEncoder indents and leaves `<`, `>` and `&` of shell commands as they are.
func jsonEncoder(out *bytes.Buffer) *json.Encoder {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc
}

// installStatusLine writes the entry into the settings file at path and reports whether the file changed.
func installStatusLine(path string, force bool) (bool, error) {
	f, err := readSettingsFile(path)
	if err != nil {
		return false, err
	}
	entry, err := json.Marshal(statusLineEntry{Type: "command", Command: statusLineCommand, RefreshInterval: statusLineRefresh})
	if err != nil {
		return false, fmt.Errorf("encode status line: %w", err)
	}
	if old, found := f.keys[statusLineKey]; found {
		var current struct {
			Command string `json:"command"`
		}
		// A value of another shape is a foreign status line.
		ours := json.Unmarshal(old, &current) == nil && current.Command == statusLineCommand
		switch {
		case sameJSON(old, entry), ours && !force:
			return false, nil
		case !force:
			return false, foreignStatusLine(path)
		}
	}
	f.keys[statusLineKey] = entry
	return true, f.write()
}

func sameJSON(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// followLinks returns the file that path names, also when the last link points to a missing file.
func followLinks(path string) (string, error) {
	cur := path
	for range maxSettingsLinks {
		// A relative link target starts at the real directory of the link.
		parent, name := filepath.Split(cur)
		if dir, err := filepath.EvalSymlinks(parent); err == nil {
			cur = filepath.Join(dir, name)
		}
		info, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) || err == nil && info.Mode()&fs.ModeSymlink == 0 {
			return cur, nil
		}
		if err != nil {
			return "", fmt.Errorf("resolve %s: %w", path, err)
		}
		target, err := os.Readlink(cur)
		if err != nil {
			return "", fmt.Errorf("resolve %s: %w", path, err)
		}
		if !filepath.IsAbs(target) {
			// Join would drop ".." before the link in front of it is resolved.
			dir, _ := filepath.Split(cur)
			target = dir + target
		}
		cur = target
	}
	return "", fmt.Errorf("resolve %s: %w", path, syscall.ELOOP)
}

// replaceFile renames a fully written temp file over dest, so a reader never sees a partial file.
func replaceFile(dest string, data []byte, mode fs.FileMode) (err error) {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, settingsDirMode); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dest)+settingsTmpSuffix)
	if err != nil {
		return fmt.Errorf("create temp in %s: %w", dir, err)
	}
	renamed := false
	defer func() {
		if !renamed {
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Chmod(mode), tmp.Sync(), tmp.Close()); err != nil {
		return fmt.Errorf("write %s: %w", tmp.Name(), err)
	}
	if err = os.Rename(tmp.Name(), dest); err != nil {
		return fmt.Errorf("rename to %s: %w", dest, err)
	}
	renamed = true
	return nil
}
