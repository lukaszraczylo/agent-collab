package registry_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func appendRaw(t *testing.T, path, text string) {
	t.Helper()
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 -- test temp dir
	require.NoError(t, err)
	_, err = fh.WriteString(text)
	require.NoError(t, err)
	require.NoError(t, fh.Close())
}

var epoch = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

func newFS(t *testing.T, commonDir string) *registry.FS {
	t.Helper()
	f := registry.NewFS(commonDir)
	f.Now = func() time.Time { return epoch }
	return f
}

func sampleTask(id string) registry.Task {
	return registry.Task{
		ID: id, Branch: registry.BranchFor(id), BaseSHA: "abc123", Owner: "agent-1",
		Worktree: "/w/" + id, Scope: []string{"pkg/" + id}, State: registry.StateActive,
	}
}

func TestFSPutGet(t *testing.T) {
	t.Parallel()

	t.Run("good roundtrip with timestamps", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f := newFS(t, dir)
		in := sampleTask("t1")
		in.Supersedes = []registry.Supersede{{Commit: "c1", Path: "a.go", Reason: "rewrite"}}
		require.NoError(t, f.Put(in))

		got, err := f.Get("t1")
		require.NoError(t, err)
		assert.True(t, epoch.Equal(got.CreatedAt))
		assert.True(t, epoch.Equal(got.UpdatedAt))
		assert.True(t, got.QueuedAt.IsZero())
		got.CreatedAt, got.UpdatedAt = time.Time{}, time.Time{}
		in.Version = registry.FormatVersion
		assert.Equal(t, in, got)
	})
	t.Run("good CreatedAt kept and UpdatedAt advances", func(t *testing.T) {
		t.Parallel()
		f := newFS(t, t.TempDir())
		require.NoError(t, f.Put(sampleTask("t1")))
		later := epoch.Add(time.Hour)
		f.Now = func() time.Time { return later }
		first, err := f.Get("t1")
		require.NoError(t, err)
		require.NoError(t, f.Put(first))
		got, err := f.Get("t1")
		require.NoError(t, err)
		assert.True(t, epoch.Equal(got.CreatedAt))
		assert.True(t, later.Equal(got.UpdatedAt))
	})
	t.Run("good json uses snake_case and omits zero queued_at", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f := newFS(t, dir)
		require.NoError(t, f.Put(sampleTask("t1")))
		raw, err := os.ReadFile(filepath.Join(dir, "collab", "tasks", "t1.json")) // #nosec G304 -- test temp dir
		require.NoError(t, err)
		var m map[string]any
		require.NoError(t, json.Unmarshal(raw, &m))
		for _, k := range []string{"id", "branch", "base_sha", "owner", "worktree", "scope", "state", "created_at", "updated_at"} {
			assert.Contains(t, m, k)
		}
		assert.NotContains(t, m, "queued_at")
	})
	t.Run("good queued_at persists", func(t *testing.T) {
		t.Parallel()
		f := newFS(t, t.TempDir())
		tk := sampleTask("t1")
		tk.State, tk.QueuedAt = registry.StateQueued, epoch.Add(time.Minute)
		require.NoError(t, f.Put(tk))
		got, err := f.Get("t1")
		require.NoError(t, err)
		assert.True(t, tk.QueuedAt.Equal(got.QueuedAt))
	})
	t.Run("good private permissions", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, newFS(t, dir).Put(sampleTask("t1")))
		for path, want := range map[string]os.FileMode{
			filepath.Join(dir, "collab"):                     0o700,
			filepath.Join(dir, "collab", "tasks"):            0o700,
			filepath.Join(dir, "collab", "tasks", "t1.json"): 0o600,
		} {
			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Equal(t, want, info.Mode().Perm(), path)
		}
	})
	t.Run("bad missing task", func(t *testing.T) {
		t.Parallel()
		_, err := newFS(t, t.TempDir()).Get("nope")
		require.ErrorIs(t, err, registry.ErrNotFound)
	})
	t.Run("bad corrupt record is a decode error", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f := newFS(t, dir)
		require.NoError(t, f.Put(sampleTask("t1")))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "collab", "tasks", "t1.json"), []byte("{"), 0o600))
		_, err := f.Get("t1")
		require.Error(t, err)
		assert.NotErrorIs(t, err, registry.ErrNotFound)
	})
}

func TestFSRejectsTraversalIDs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := newFS(t, dir)
	for _, id := range []string{"../escape", "a/b", "..", "", ".hidden", "UP", strings.Repeat("a", 64), "x/../../y"} {
		t.Run("bad "+id, func(t *testing.T) {
			t.Parallel()
			tk := sampleTask("ok")
			tk.ID = id
			require.ErrorIs(t, f.Put(tk), registry.ErrInvalidID)
			_, err := f.Get(id)
			require.ErrorIs(t, err, registry.ErrInvalidID)
		})
	}
	t.Run("good nothing written outside the registry", func(t *testing.T) {
		t.Parallel()
		_, err := os.Stat(filepath.Join(dir, "escape.json"))
		assert.ErrorIs(t, err, os.ErrNotExist)
		_, err = os.Stat(filepath.Join(dir, "collab", "escape.json"))
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
}

func TestFSPutIsAtomic(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := newFS(t, dir)
	const (
		size    = 256 * 1024
		writers = 4
		rounds  = 25
	)
	tk := sampleTask("big")
	tk.Detail = strings.Repeat("a", size)
	require.NoError(t, f.Put(tk))

	stop := make(chan struct{})
	var readers sync.WaitGroup
	readErrs := make(chan string, 1)
	readers.Add(1)
	go func() {
		defer readers.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			got, err := f.Get("big")
			if err != nil {
				readErrs <- "get: " + err.Error()
				return
			}
			if len(got.Detail) != size || strings.Count(got.Detail, got.Detail[:1]) != size {
				readErrs <- "partial or mixed record observed"
				return
			}
		}
	}()

	var writersWG sync.WaitGroup
	for w := range writers {
		writersWG.Add(1)
		go func() {
			defer writersWG.Done()
			c := strconv.Itoa(w)
			for range rounds {
				next := tk
				next.Detail = strings.Repeat(c, size)
				assert.NoError(t, f.Put(next))
			}
		}()
	}
	writersWG.Wait()
	close(stop)
	readers.Wait()
	select {
	case msg := <-readErrs:
		t.Fatal(msg)
	default:
	}

	entries, err := os.ReadDir(filepath.Join(dir, "collab", "tasks"))
	require.NoError(t, err)
	require.Len(t, entries, 1, "temp files must not outlive Put")
	assert.Equal(t, "big.json", entries[0].Name())
}

func TestFSList(t *testing.T) {
	t.Parallel()
	t.Run("edge empty registry", func(t *testing.T) {
		t.Parallel()
		got, err := newFS(t, t.TempDir()).List()
		require.NoError(t, err)
		assert.Empty(t, got)
	})
	t.Run("good sorted by id", func(t *testing.T) {
		t.Parallel()
		f := newFS(t, t.TempDir())
		// "a.b" sorts before "a-b"? File order differs from id order for ".json" suffixes.
		for _, id := range []string{"b", "a.b", "a", "a-b"} {
			require.NoError(t, f.Put(sampleTask(id)))
		}
		got, err := f.List()
		require.NoError(t, err)
		var ids []string
		for _, tk := range got {
			ids = append(ids, tk.ID)
		}
		assert.Equal(t, []string{"a", "a-b", "a.b", "b"}, ids)
	})
	t.Run("edge ignores stray and temp files", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f := newFS(t, dir)
		require.NoError(t, f.Put(sampleTask("t1")))
		tasks := filepath.Join(dir, "collab", "tasks")
		require.NoError(t, os.WriteFile(filepath.Join(tasks, ".t2.json.123.tmp"), []byte("{"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(tasks, "notes.txt"), []byte("x"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(tasks, "Bad Name.json"), []byte("{}"), 0o600))
		require.NoError(t, os.Mkdir(filepath.Join(tasks, "dir.json"), 0o700))
		got, err := f.List()
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "t1", got[0].ID)
	})
	t.Run("bad corrupt record fails the listing", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f := newFS(t, dir)
		require.NoError(t, f.Put(sampleTask("t1")))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "collab", "tasks", "t1.json"), []byte("{"), 0o600))
		_, err := f.List()
		require.Error(t, err)
	})
}

func TestFSJournal(t *testing.T) {
	t.Parallel()
	t.Run("edge no journal yet", func(t *testing.T) {
		t.Parallel()
		got, err := newFS(t, t.TempDir()).Entries()
		require.NoError(t, err)
		assert.Empty(t, got)
	})
	t.Run("good append order and default time", func(t *testing.T) {
		t.Parallel()
		f := newFS(t, t.TempDir())
		explicit := epoch.Add(-time.Hour)
		require.NoError(t, f.Journal(registry.Entry{Event: "start", Task: "t1"}))
		require.NoError(t, f.Journal(registry.Entry{Event: "land", Task: "t1", Time: explicit, Fields: map[string]string{"sha": "abc"}}))
		got, err := f.Entries()
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, "start", got[0].Event)
		assert.True(t, epoch.Equal(got[0].Time))
		assert.True(t, explicit.Equal(got[1].Time))
		assert.Equal(t, map[string]string{"sha": "abc"}, got[1].Fields)
	})
	t.Run("good one json line per entry with private mode", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, newFS(t, dir).Journal(registry.Entry{Event: "multi\nline"}))
		path := filepath.Join(dir, "collab", "journal.jsonl")
		raw, err := os.ReadFile(path) // #nosec G304 -- test temp dir
		require.NoError(t, err)
		assert.Equal(t, 1, strings.Count(string(raw), "\n"))
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	})
	t.Run("edge concurrent appends keep every line intact", func(t *testing.T) {
		t.Parallel()
		f := newFS(t, t.TempDir())
		const n = 50
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				assert.NoError(t, f.Journal(registry.Entry{Event: "e", Task: "t", Fields: map[string]string{"pad": strings.Repeat("x", 2000+i)}}))
			}()
		}
		wg.Wait()
		got, err := f.Entries()
		require.NoError(t, err)
		assert.Len(t, got, n)
	})
	t.Run("bad corrupt journal line", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f := newFS(t, dir)
		require.NoError(t, f.Journal(registry.Entry{Event: "ok"}))
		path := filepath.Join(dir, "collab", "journal.jsonl")
		fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 -- test temp dir
		require.NoError(t, err)
		_, err = fh.WriteString("not json\n")
		require.NoError(t, err)
		require.NoError(t, fh.Close())
		got, err := f.Entries()
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "ok", got[0].Event)
	})
	t.Run("edge corrupt line in the middle is counted exactly", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f := newFS(t, dir)
		path := filepath.Join(dir, "collab", "journal.jsonl")
		require.NoError(t, f.Journal(registry.Entry{Event: "a"}))
		appendRaw(t, path, "not json\n{\"broken\n")
		require.NoError(t, f.Journal(registry.Entry{Event: "b"}))
		got, skipped, err := f.ReadEntries()
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, "a", got[0].Event)
		assert.Equal(t, "b", got[1].Event)
		assert.Equal(t, 2, skipped)
	})
	t.Run("good only recovery events are fsynced", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			event string
			want  int
		}{
			{"landing-intent", 1}, {"landed", 1}, {"start", 0}, {"", 0},
		}
		for _, tt := range tests {
			f := newFS(t, t.TempDir())
			syncs := 0
			registry.SetSyncFile(f, func(*os.File) error { syncs++; return nil })
			require.NoError(t, f.Journal(registry.Entry{Event: tt.event}))
			assert.Equal(t, tt.want, syncs, tt.event)
		}
	})
	t.Run("bad sync failure is reported", func(t *testing.T) {
		t.Parallel()
		f := newFS(t, t.TempDir())
		registry.SetSyncFile(f, func(*os.File) error { return os.ErrInvalid })
		require.ErrorIs(t, f.Journal(registry.Entry{Event: "landed"}), os.ErrInvalid)
		require.NoError(t, f.Journal(registry.Entry{Event: "start"}))
	})
	t.Run("edge torn last line is skipped and counted", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f := newFS(t, dir)
		require.NoError(t, f.Journal(registry.Entry{Event: "a"}))
		require.NoError(t, f.Journal(registry.Entry{Event: "b"}))
		path := filepath.Join(dir, "collab", "journal.jsonl")
		fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 -- test temp dir
		require.NoError(t, err)
		_, err = fh.WriteString(`{"time":"2026-01-01T00:00:00Z","ev`)
		require.NoError(t, err)
		require.NoError(t, fh.Close())

		got, err := f.Entries()
		require.NoError(t, err)
		require.Len(t, got, 2)
		_, skipped, err := f.ReadEntries()
		require.NoError(t, err)
		assert.Equal(t, 1, skipped)
	})
}

func TestFSRecordIDMustMatchFileName(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*registry.FS, string) {
		t.Helper()
		dir := t.TempDir()
		f := newFS(t, dir)
		require.NoError(t, f.Put(sampleTask("x")))
		path := filepath.Join(dir, "collab", "tasks", "x.json")
		raw, err := os.ReadFile(path) // #nosec G304 -- test temp dir
		require.NoError(t, err)
		mod := strings.Replace(string(raw), `"id": "x"`, `"id": "../../../victim"`, 1)
		require.NotEqual(t, string(raw), mod)
		require.NoError(t, os.WriteFile(path, []byte(mod), 0o600)) // #nosec G703 -- test temp dir
		return f, path
	}
	t.Run("bad Get rejects a mismatched id", func(t *testing.T) {
		t.Parallel()
		f, _ := setup(t)
		_, err := f.Get("x")
		require.ErrorIs(t, err, registry.ErrCorrupt)
	})
	t.Run("bad List names the file", func(t *testing.T) {
		t.Parallel()
		f, path := setup(t)
		_, err := f.List()
		require.ErrorIs(t, err, registry.ErrCorrupt)
		assert.Contains(t, err.Error(), path)
	})
}

func TestFSLock(t *testing.T) {
	t.Parallel()
	lockers := map[string]func(f *registry.FS, ctx context.Context) (func() error, error){
		"Lock":     func(f *registry.FS, ctx context.Context) (func() error, error) { return f.Lock(ctx) },
		"LandLock": func(f *registry.FS, ctx context.Context) (func() error, error) { return f.LandLock(ctx, true) },
	}
	for name, lock := range lockers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()

			t.Run("good second FS waits until first unlocks", func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				a, b := newFS(t, dir), newFS(t, dir)
				unlockA, err := lock(a, ctx)
				require.NoError(t, err)

				acquired := make(chan struct{})
				go func() {
					unlockB, err := lock(b, ctx)
					if assert.NoError(t, err) {
						close(acquired)
						assert.NoError(t, unlockB())
					}
				}()
				select {
				case <-acquired:
					t.Fatal("second lock acquired while the first is held")
				case <-time.After(150 * time.Millisecond):
				}
				require.NoError(t, unlockA())
				select {
				case <-acquired:
				case <-time.After(5 * time.Second):
					t.Fatal("second lock never acquired after unlock")
				}
			})
			t.Run("bad context cancelled while waiting", func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				a, b := newFS(t, dir), newFS(t, dir)
				unlockA, err := lock(a, ctx)
				require.NoError(t, err)
				t.Cleanup(func() { assert.NoError(t, unlockA()) })

				cctx, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
				defer cancel()
				start := time.Now()
				_, err = lock(b, cctx)
				require.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Less(t, time.Since(start), 5*time.Second)
			})
			t.Run("edge already cancelled context", func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				a, b := newFS(t, dir), newFS(t, dir)
				unlockA, err := lock(a, ctx)
				require.NoError(t, err)
				t.Cleanup(func() { assert.NoError(t, unlockA()) })
				cctx, cancel := context.WithCancel(ctx)
				cancel()
				_, err = lock(b, cctx)
				require.ErrorIs(t, err, context.Canceled)
			})
			t.Run("edge unlock is idempotent and releases once", func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				a, b := newFS(t, dir), newFS(t, dir)
				unlockA, err := lock(a, ctx)
				require.NoError(t, err)
				require.NoError(t, unlockA())
				unlockB, err := lock(b, ctx)
				require.NoError(t, err)
				t.Cleanup(func() { assert.NoError(t, unlockB()) })
				require.NoError(t, unlockA(), "second unlock must not release B's lock")

				cctx, cancel := context.WithTimeout(ctx, 60*time.Millisecond)
				defer cancel()
				_, err = lock(a, cctx)
				require.ErrorIs(t, err, context.DeadlineExceeded)
			})
		})
	}

	t.Run("good Lock and LandLock are independent", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f := newFS(t, dir)
		u1, err := f.Lock(context.Background())
		require.NoError(t, err)
		u2, err := f.LandLock(context.Background(), false)
		require.NoError(t, err)
		require.NoError(t, u1())
		require.NoError(t, u2())
	})
	t.Run("bad LandLock without wait is busy", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		a, b := newFS(t, dir), newFS(t, dir)
		unlockA, err := a.LandLock(context.Background(), false)
		require.NoError(t, err)
		_, err = b.LandLock(context.Background(), false)
		require.ErrorIs(t, err, registry.ErrBusy)
		require.NoError(t, unlockA())
		unlockB, err := b.LandLock(context.Background(), false)
		require.NoError(t, err)
		require.NoError(t, unlockB())
	})
	t.Run("good exclusion protects a read-modify-write file counter", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		const workers, rounds = 6, 10
		counterPath := filepath.Join(dir, "counter")
		require.NoError(t, os.WriteFile(counterPath, []byte("0"), 0o600))
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				f := newFS(t, dir)
				for range rounds {
					unlock, err := f.Lock(context.Background())
					if !assert.NoError(t, err) {
						return
					}
					// A file counter: flock is invisible to the race detector, so shared memory would false-positive.
					raw, err := os.ReadFile(counterPath) // #nosec G304 -- test temp dir
					assert.NoError(t, err)
					n, err := strconv.Atoi(string(raw))
					assert.NoError(t, err)
					time.Sleep(time.Millisecond)
					assert.NoError(t, os.WriteFile(counterPath, []byte(strconv.Itoa(n+1)), 0o600))
					assert.NoError(t, unlock())
				}
			}()
		}
		wg.Wait()
		raw, err := os.ReadFile(counterPath) // #nosec G304 -- test temp dir
		require.NoError(t, err)
		assert.Equal(t, strconv.Itoa(workers*rounds), string(raw))
	})
}

func TestFSScanReportsUnreadableFiles(t *testing.T) {
	t.Parallel()
	common := t.TempDir()
	reg := registry.NewFS(common)
	require.NoError(t, reg.Put(registry.Task{ID: "good", Branch: "agent/good", State: registry.StateActive}))
	bad := filepath.Join(common, "collab", "tasks", "bad.json")
	require.NoError(t, os.WriteFile(bad, []byte("{broken"), 0o600))

	tasks, unreadable, err := reg.Scan()
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	assert.Equal(t, "good", tasks[0].ID)
	require.Len(t, unreadable, 1)
	assert.Equal(t, bad, unreadable[0].Path)
	require.ErrorIs(t, unreadable[0].Err, registry.ErrCorrupt)

	_, err = reg.List()
	require.ErrorIs(t, err, registry.ErrCorrupt)
	assert.Contains(t, err.Error(), bad)
}

func TestFSFormatVersion(t *testing.T) {
	t.Parallel()
	writeTask := func(t *testing.T, common, body string) {
		t.Helper()
		dir := filepath.Join(common, "collab", "tasks")
		require.NoError(t, os.MkdirAll(dir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "t1.json"), []byte(body), 0o600))
	}

	t.Run("good Put stamps the format version on task and journal", func(t *testing.T) {
		t.Parallel()
		f := newFS(t, t.TempDir())
		require.NoError(t, f.Put(sampleTask("t1")))
		require.NoError(t, f.Journal(registry.Entry{Event: "started", Task: "t1"}))

		got, err := f.Get("t1")
		require.NoError(t, err)
		assert.Equal(t, registry.FormatVersion, got.Version)
		entries, err := f.Entries()
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, registry.FormatVersion, entries[0].Version)
	})
	t.Run("good record without a version still loads", func(t *testing.T) {
		t.Parallel()
		common := t.TempDir()
		writeTask(t, common, `{"id":"t1","state":"active"}`)

		got, err := newFS(t, common).Get("t1")
		require.NoError(t, err)
		assert.Equal(t, 0, got.Version)
	})
	t.Run("bad newer record fails Get, List and Scan with ErrNewerFormat", func(t *testing.T) {
		t.Parallel()
		common := t.TempDir()
		writeTask(t, common, `{"id":"t1","state":"active","version":`+strconv.Itoa(registry.FormatVersion+1)+`}`)
		f := newFS(t, common)

		_, err := f.Get("t1")
		require.ErrorIs(t, err, registry.ErrNewerFormat)
		assert.Contains(t, err.Error(), "upgrade collab")
		_, err = f.List()
		require.ErrorIs(t, err, registry.ErrNewerFormat)
		_, _, err = f.Scan()
		require.ErrorIs(t, err, registry.ErrNewerFormat)
	})
}

func TestFSLockHolder(t *testing.T) {
	t.Parallel()
	pid := strconv.Itoa(os.Getpid())

	t.Run("good busy error names the holder pid", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		a, b := newFS(t, dir), newFS(t, dir)
		unlock, err := a.LandLock(context.Background(), false)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, unlock()) })

		_, err = b.LandLock(context.Background(), false)

		require.ErrorIs(t, err, registry.ErrBusy)
		assert.Contains(t, err.Error(), "held by pid "+pid)
	})
	t.Run("good cancelled wait names the holder pid", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		a, b := newFS(t, dir), newFS(t, dir)
		unlock, err := a.LandLock(context.Background(), false)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, unlock()) })
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err = b.LandLock(ctx, true)

		require.ErrorIs(t, err, registry.ErrBusy)
		require.ErrorIs(t, err, context.Canceled)
		assert.Contains(t, err.Error(), "held by pid "+pid)
	})
	t.Run("good lock file without a pid gives a plain busy error", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		a, b := newFS(t, dir), newFS(t, dir)
		unlock, err := a.LandLock(context.Background(), false)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, unlock()) })
		require.NoError(t, os.WriteFile(filepath.Join(dir, "collab", "land.lock"), []byte("junk"), 0o600))

		_, err = b.LandLock(context.Background(), false)

		require.ErrorIs(t, err, registry.ErrBusy)
		assert.NotContains(t, err.Error(), "held by pid")
	})
}
