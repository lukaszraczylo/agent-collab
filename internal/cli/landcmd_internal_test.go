package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/lukaszraczylo/agent-collab/internal/check"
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
		{"held", []queue.Outcome{{State: registry.StateQueued, Held: []string{"infra/x"}}}, ExitIncomplete},
		{"queued and skipped", []queue.Outcome{{State: registry.StateQueued, Detail: "skipped: submitted again"}}, ExitOK},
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

func TestPrintOutcomeDetails(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		want string
		in   queue.Outcome
	}{
		{
			name: "rejected shows class and reason",
			in:   queue.Outcome{Task: "a", State: registry.StateRejected, Class: "test", Reason: "gate failed: make test, 12s", Detail: "make test (exit 1)"},
			want: "a: rejected\n  reason: test: gate failed: make test, 12s\n  make test (exit 1)\n",
		},
		{
			name: "bounced shows cause",
			in:   queue.Outcome{Task: "a", State: registry.StateActive, Class: "commit", Detail: "branch tip moved"},
			want: "a: bounced\n  cause: commit\n  branch tip moved\n",
		},
		{
			name: "landed shows timing, protected paths and waived findings",
			in: queue.Outcome{
				Task: "a", State: registry.StateLanded, Head: "0123456789abcdef", Timing: "rebase 0.4s, gates 12.0s",
				Protected: []string{"infra/x", ".collab.yaml"},
				Waived:    []check.Finding{{Check: "guard", Path: "a.txt", Commit: "abc123", Reason: "rewrite"}},
			},
			want: "a: landed at 01234567\n  timing: rebase 0.4s, gates 12.0s\n  protected-landed: infra/x, .collab.yaml\n  waived: guard a.txt in abc123: rewrite\n",
		},
		{
			name: "held",
			in:   queue.Outcome{Task: "a", State: registry.StateQueued, Held: []string{"infra/x"}, Detail: "held: touches protected paths infra/x"},
			want: "a: held\n  held: touches protected paths infra/x\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			a := &app{env: Env{Stdout: &out}}
			a.printOutcome(tc.in)
			assert.Equal(t, tc.want, out.String())
		})
	}
}

func TestPrintWarn(t *testing.T) {
	t.Parallel()
	var errOut bytes.Buffer
	a := &app{env: Env{Stderr: &errOut}}
	a.printWarn("journal has 1 unreadable lines")
	assert.Equal(t, "collab: warning: journal has 1 unreadable lines\n", errOut.String())
}
