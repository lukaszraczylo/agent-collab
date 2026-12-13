package queue_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const staleSHA = "1111111111111111111111111111111111111111"

func (e *env) warnings() *[]string {
	var got []string
	e.opts.OnWarn = func(s string) { got = append(got, s) }
	return &got
}

func (e *env) journalIntent(id, sha, head, before string) {
	e.t.Helper()
	require.NoError(e.t, e.reg.Journal(registry.Entry{Event: queue.EventLandingIntent, Task: id, Fields: map[string]string{
		queue.FieldSubmitted: sha, queue.FieldHead: head, queue.FieldBaseBefore: before,
	}}))
}

func TestRecoveryIgnoresAndReportsAnIntentOfAnotherSubmission(t *testing.T) {
	t.Parallel()
	t.Run("queued task", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		task := e.addTask("t1", map[string]string{"a.txt": "a\n"})
		base := e.baseSHA()
		// The stale intent names a head that is already on the base: trusted, it would end the task unlanded.
		e.journalIntent("t1", staleSHA, base, base)
		warns := e.warnings()

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State)
		assert.NotEqual(t, base, e.baseSHA(), "the task lands for real")
		assert.NotContains(t, e.events(queue.EventLanded)[0].Fields, queue.FieldRecovered)
		require.Len(t, *warns, 1)
		assert.Contains(t, (*warns)[0], "t1")
		assert.Contains(t, (*warns)[0], staleSHA)
		assert.Contains(t, (*warns)[0], task.SubmittedSHA)
		assert.Len(t, e.events("recovery-warning"), 1)
	})
	t.Run("landed task", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		base := e.baseSHA()
		e.setTask("t1", func(tk *registry.Task) { tk.State = registry.StateLanded })
		e.journalIntent("t1", staleSHA, base, base)
		warns := e.warnings()

		out := e.mustLand()

		assert.Empty(t, out, "the intent is not this submission's, so no recovery")
		assert.Empty(t, e.events(queue.EventLanded))
		require.Len(t, *warns, 1)
		assert.Contains(t, (*warns)[0], staleSHA)
	})
	t.Run("an intent that a later settlement closed is not reported", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		base := e.baseSHA()
		e.journalIntent("t1", staleSHA, base, base)
		require.NoError(t, e.reg.Journal(registry.Entry{Event: queue.EventRejected, Task: "t1"}))
		warns := e.warnings()

		e.mustLand()

		assert.Empty(t, *warns)
	})
}

func TestRecoveryWarnsOnUnreadableJournalLines(t *testing.T) {
	t.Parallel()
	t.Run("queued task without intent", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		appendJournal(t, e.common, "this is not json\n")
		warns := e.warnings()

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State)
		require.NotEmpty(t, *warns)
		assert.Contains(t, (*warns)[0], "unreadable")
		assert.Contains(t, (*warns)[0], "t1")
	})
	t.Run("landed task whose landed entry is missing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		e.setTask("t1", func(tk *registry.Task) { tk.State = registry.StateLanded })
		appendJournal(t, e.common, "{broken\n")
		warns := e.warnings()

		e.mustLand()

		require.NotEmpty(t, *warns)
		assert.Contains(t, (*warns)[0], "unreadable")
	})
	t.Run("clean journal stays quiet", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		warns := e.warnings()
		e.mustLand()
		assert.Empty(t, *warns)
	})
}

func appendJournal(t *testing.T, common, line string) {
	t.Helper()
	path := filepath.Join(common, "collab", "journal.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, fileMode) // #nosec G304 -- test temp dir
	require.NoError(t, err)
	_, err = f.WriteString(line)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}
