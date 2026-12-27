package cli_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

func TestFormerHolderCannotSync(t *testing.T) {
	h, a, b, _ := handoffSessions(t)
	h.mustOK(a.run("", "start", "one", "--scope", "pkg/one"))
	h.mustOK(a.run("", "handoff", "one"))
	h.mustOK(b.run("", "handoff", "accept", "one"))

	r := a.run("", "sync", "one")

	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, "moved to another session")
}
