package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestLandExitCode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   []queue.Outcome
		want int
	}{
		{"landed only", []queue.Outcome{{Task: "a", State: registry.StateLanded}}, ExitOK},
		{"skipped only", []queue.Outcome{{Task: "a", State: registry.StateAbandoned, Detail: "no longer queued"}}, ExitOK},
		{"landed and skipped", []queue.Outcome{{State: registry.StateLanded}, {State: registry.State("skipped")}}, ExitOK},
		{"conflict", []queue.Outcome{{State: registry.StateConflict}}, ExitIncomplete},
		{"rejected", []queue.Outcome{{State: registry.StateLanded}, {State: registry.StateRejected}}, ExitIncomplete},
		{"bounced", []queue.Outcome{{State: registry.StateActive}}, ExitIncomplete},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, landExit(tc.in))
		})
	}
}

func TestPrintOutcomeSkipped(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	a := &app{env: Env{Stdout: &out}}
	a.printOutcome(queue.Outcome{Task: "q", State: registry.StateAbandoned, Detail: "abandoned while queued"})
	assert.Equal(t, "q: skipped\n  abandoned while queued\n", out.String())
}

func TestPrintGateStart(t *testing.T) {
	t.Parallel()
	var errOut bytes.Buffer
	a := &app{env: Env{Stderr: &errOut}}
	a.printGateStart(queue.GateStart{Task: "t1", Command: "make test", Log: "/r/.git/collab/logs/t1.log", N: 2, Total: 3})
	assert.Equal(t, "collab: t1: gate 2/3 make test (log: /r/.git/collab/logs/t1.log)\n", errOut.String())
}
