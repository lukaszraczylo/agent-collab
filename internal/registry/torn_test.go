package registry_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestFSJournalAfterTornLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := newFS(t, dir)
	require.NoError(t, f.Journal(registry.Entry{Event: "a"}))
	fh, err := os.OpenFile(filepath.Join(dir, "collab", "journal.jsonl"), os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 -- test temp dir
	require.NoError(t, err)
	_, err = fh.WriteString(`{"time":"2026-01-01T00:00:00Z","ev`)
	require.NoError(t, err)
	require.NoError(t, fh.Close())
	require.NoError(t, f.Journal(registry.Entry{Event: "landed"}))

	got, skipped, err := f.ReadEntries()
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "landed", got[1].Event)
	assert.Equal(t, 1, skipped)
}
