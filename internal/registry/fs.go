package registry

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	stateDirName = "collab"
	tasksDirName = "tasks"
	journalName  = "journal.jsonl"
	lockName     = "registry.lock"
	landLockName = "land.lock"
	taskExt      = ".json"
	tmpSuffix    = ".tmp"

	dirMode  = 0o700
	fileMode = 0o600

	lockPoll = 10 * time.Millisecond
)

// durableEvents are journal events that crash recovery reads, so Journal fsyncs them.
// internal/queue owns the names (EventLandingIntent, EventLanded); it cannot be imported here.
var durableEvents = map[string]struct{}{
	"landing-intent": {},
	"landed":         {},
}

// FS is the filesystem Registry under <commonDir>/collab.
type FS struct {
	// Now supplies timestamps; NewFS sets time.Now.
	Now func() time.Time
	// syncFile replaces File.Sync in tests.
	syncFile func(*os.File) error
	dir      string
}

var _ Registry = (*FS)(nil)

// NewFS returns a Registry rooted at commonDir/collab. Nothing is created until first use.
func NewFS(commonDir string) *FS {
	return &FS{Now: time.Now, dir: filepath.Join(commonDir, stateDirName)}
}

func (f *FS) now() time.Time {
	if f.Now == nil {
		return time.Now()
	}
	return f.Now()
}

func (f *FS) tasksDir() string { return filepath.Join(f.dir, tasksDirName) }

func (f *FS) taskPath(id string) string { return filepath.Join(f.tasksDir(), id+taskExt) }

// Lock implements Registry.
func (f *FS) Lock(ctx context.Context) (func() error, error) {
	return f.flock(ctx, lockName, true)
}

// LandLock implements Registry.
func (f *FS) LandLock(ctx context.Context, wait bool) (func() error, error) {
	return f.flock(ctx, landLockName, wait)
}

// flock uses one open file description per call, so it also excludes goroutines of this process.
func (f *FS) flock(ctx context.Context, name string, wait bool) (func() error, error) {
	if err := os.MkdirAll(f.dir, dirMode); err != nil {
		return nil, fmt.Errorf("create %s: %w", f.dir, err)
	}
	path := filepath.Join(f.dir, name)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, fileMode) // #nosec G304 -- fixed name under the registry dir
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) // #nosec G115 -- fd fits in int
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return nil, closeAfter(file, fmt.Errorf("lock %s: %w", path, err))
		}
		if !wait {
			return nil, closeAfter(file, fmt.Errorf("lock %s%s: %w", path, holderText(path), ErrBusy))
		}
		select {
		case <-ctx.Done():
			return nil, closeAfter(file, fmt.Errorf("lock %s%s: %w: %w", path, holderText(path), ErrBusy, ctx.Err()))
		case <-time.After(lockPoll):
		}
	}
	if err := writeHolder(file); err != nil {
		return nil, closeAfter(file, fmt.Errorf("record holder in %s: %w", path, err))
	}
	var once sync.Once
	var unlockErr error
	return func() error {
		once.Do(func() {
			// Closing the descriptor releases the flock.
			if err := file.Close(); err != nil {
				unlockErr = fmt.Errorf("unlock %s: %w", path, err)
			}
		})
		return unlockErr
	}, nil
}

// writeHolder replaces the lock file content with this process id. The flock is the lock; the
// id only tells a blocked caller who to look at.
func writeHolder(file *os.File) error {
	if err := file.Truncate(0); err != nil {
		return err
	}
	_, err := file.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0)
	return err
}

// holderText describes the pid in a lock file, or is empty when the file holds none.
func holderText(path string) string {
	data, err := os.ReadFile(path) // #nosec G304 -- fixed name under the registry dir
	if err != nil {
		return ""
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return ""
	}
	return fmt.Sprintf(" (held by pid %d)", pid)
}

func closeAfter(file *os.File, err error) error {
	if cerr := file.Close(); cerr != nil {
		return errors.Join(err, cerr)
	}
	return err
}

// Get implements Registry.
func (f *FS) Get(id string) (Task, error) {
	if err := ValidID(id); err != nil {
		return Task{}, err
	}
	path := f.taskPath(id)
	data, err := os.ReadFile(path) // #nosec G304 -- id validated, no separators possible
	if errors.Is(err, fs.ErrNotExist) {
		return Task{}, fmt.Errorf("task %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return Task{}, fmt.Errorf("read %s: %w", path, err)
	}
	var t Task
	if err := json.Unmarshal(data, &t); err != nil {
		return Task{}, fmt.Errorf("decode %s: %w: %w", path, ErrCorrupt, err)
	}
	if t.ID != id {
		return Task{}, fmt.Errorf("%w: %s holds id %q", ErrCorrupt, path, t.ID)
	}
	if t.Version > gatedVersion {
		return Task{}, fmt.Errorf("task %q has format version %d, this collab reads up to %d: %w", id, t.Version, gatedVersion, ErrNewerFormat)
	}
	return t, nil
}

// Put implements Registry.
func (f *FS) Put(t Task) error {
	if err := ValidID(t.ID); err != nil {
		return err
	}
	now := f.now()
	t.UpdatedAt = now
	t.Version = FormatVersion
	if len(t.Gates) > 0 {
		t.Version = gatedVersion
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return fmt.Errorf("encode task %q: %w", t.ID, err)
	}
	if err := os.MkdirAll(f.tasksDir(), dirMode); err != nil {
		return fmt.Errorf("create %s: %w", f.tasksDir(), err)
	}
	return writeAtomic(f.tasksDir(), f.taskPath(t.ID), data)
}

// writeAtomic renames a fully written temp file into place so readers never see a partial file.
func writeAtomic(dir, dest string, data []byte) (err error) {
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dest)+".*"+tmpSuffix)
	if err != nil {
		return fmt.Errorf("create temp in %s: %w", dir, err)
	}
	renamed := false
	defer func() {
		if err != nil && !renamed {
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", tmp.Name(), err), tmp.Close())
	}
	if err = tmp.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync %s: %w", tmp.Name(), err), tmp.Close())
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp.Name(), err)
	}
	if err = os.Rename(tmp.Name(), dest); err != nil {
		return fmt.Errorf("rename to %s: %w", dest, err)
	}
	renamed = true
	return syncDir(dir)
}

// syncDir flushes a directory so a rename in it survives a crash.
func syncDir(dir string) (err error) {
	d, err := os.Open(dir) // #nosec G304 -- the registry's own directory
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer func() { err = errors.Join(err, d.Close()) }()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}

// List implements Registry.
func (f *FS) List() ([]Task, error) {
	tasks, bad, err := f.Scan()
	if err != nil {
		return nil, err
	}
	if len(bad) > 0 {
		return nil, bad[0].Err
	}
	return tasks, nil
}

// Scan implements Registry.
func (f *FS) Scan() ([]Task, []Unreadable, error) {
	entries, err := os.ReadDir(f.tasksDir())
	if errors.Is(err, fs.ErrNotExist) {
		return []Task{}, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", f.tasksDir(), err)
	}
	tasks := make([]Task, 0, len(entries))
	var bad []Unreadable
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, taskExt) {
			continue
		}
		id := strings.TrimSuffix(name, taskExt)
		t, err := f.Get(id)
		switch {
		case errors.Is(err, ErrInvalidID):
			continue
		case errors.Is(err, ErrCorrupt):
			bad = append(bad, Unreadable{Path: f.taskPath(id), Err: err})
			continue
		case err != nil:
			return nil, nil, err
		}
		tasks = append(tasks, t)
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].ID < tasks[j].ID })
	return tasks, bad, nil
}

// Journal implements Registry.
func (f *FS) Journal(e Entry) error {
	if e.Time.IsZero() {
		e.Time = f.now()
	}
	e.Version = FormatVersion
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode journal entry %q: %w", e.Event, err)
	}
	line = append(line, '\n')
	if err := os.MkdirAll(f.dir, dirMode); err != nil {
		return fmt.Errorf("create %s: %w", f.dir, err)
	}
	path := filepath.Join(f.dir, journalName)
	_, statErr := os.Stat(path)
	created := errors.Is(statErr, fs.ErrNotExist)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, fileMode) // #nosec G304 -- fixed name under the registry dir
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	torn, err := endsTorn(file)
	if err != nil {
		return errors.Join(fmt.Errorf("read %s: %w", path, err), file.Close())
	}
	// A crash can leave half a line; the newline keeps this entry out of it.
	if torn {
		line = append([]byte{'\n'}, line...)
	}
	// One write call keeps concurrent O_APPEND lines from interleaving.
	if _, err := file.Write(line); err != nil {
		return errors.Join(fmt.Errorf("append %s: %w", path, err), file.Close())
	}
	if _, durable := durableEvents[e.Event]; durable {
		if err := f.sync(file); err != nil {
			return errors.Join(fmt.Errorf("sync %s: %w", path, err), file.Close())
		}
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	if created {
		return syncDir(f.dir)
	}
	return nil
}

// endsTorn reports a file whose last line has no newline.
func endsTorn(file *os.File) (bool, error) {
	info, err := file.Stat()
	if err != nil || info.Size() == 0 {
		return false, err
	}
	last := make([]byte, 1)
	if _, err := file.ReadAt(last, info.Size()-1); err != nil {
		return false, err
	}
	return last[0] != '\n', nil
}

func (f *FS) sync(file *os.File) error {
	if f.syncFile != nil {
		return f.syncFile(file)
	}
	return file.Sync()
}

// Entries implements Registry. It silently skips lines that do not decode; recovery callers
// must use ReadEntries so a damaged journal is noticed.
func (f *FS) Entries() ([]Entry, error) {
	out, _, err := f.ReadEntries()
	return out, err
}

// ReadEntries returns the decodable journal entries and the number of lines it skipped.
// It is the API for recovery code, which must act on a non-zero skip count.
func (f *FS) ReadEntries() ([]Entry, int, error) {
	path := filepath.Join(f.dir, journalName)
	data, err := os.ReadFile(path) // #nosec G304 -- fixed name under the registry dir
	if errors.Is(err, fs.ErrNotExist) {
		return []Entry{}, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("read %s: %w", path, err)
	}
	out := []Entry{}
	skipped := 0
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, len(data)+1)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			skipped++
			continue
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		return nil, 0, fmt.Errorf("scan %s: %w", path, err)
	}
	return out, skipped, nil
}
