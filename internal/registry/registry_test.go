package registry_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

func TestValidID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		id   string
		ok   bool
	}{
		{name: "good simple", id: "fix-login", ok: true},
		{name: "good digits first", id: "7up", ok: true},
		{name: "good dots and underscores", id: "a.b_c-d", ok: true},
		{name: "edge single char", id: "a", ok: true},
		{name: "edge 63 chars", id: strings.Repeat("a", 63), ok: true},
		{name: "bad 64 chars", id: strings.Repeat("a", 64)},
		{name: "bad empty", id: ""},
		{name: "bad uppercase", id: "Fix"},
		{name: "bad leading dot", id: ".hidden"},
		{name: "bad leading dash", id: "-x"},
		{name: "bad slash", id: "a/b"},
		{name: "bad traversal", id: "../x"},
		{name: "bad dotdot", id: ".."},
		{name: "bad space", id: "a b"},
		{name: "bad newline", id: "a\nb"},
		{name: "bad non-ascii", id: "é"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := registry.ValidID(tt.id)
			if tt.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, registry.ErrInvalidID)
		})
	}
}

func TestBranchAndID(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "agent/x1", registry.BranchFor("x1"))
	tests := []struct {
		name   string
		branch string
		id     string
		ok     bool
	}{
		{name: "good roundtrip", branch: "agent/x1", id: "x1", ok: true},
		{name: "good dotted", branch: "agent/a.b", id: "a.b", ok: true},
		{name: "bad other prefix", branch: "feature/x1"},
		{name: "bad main", branch: "main"},
		{name: "bad empty id", branch: "agent/"},
		{name: "bad nested", branch: "agent/a/b"},
		{name: "bad invalid id", branch: "agent/Up"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			id, ok := registry.IDFromBranch(tt.branch)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.id, id)
		})
	}
}

func TestStateLive(t *testing.T) {
	t.Parallel()
	tests := []struct {
		state registry.State
		live  bool
	}{
		{registry.StateActive, true},
		{registry.StateQueued, true},
		{registry.StateConflict, true},
		{registry.StateRejected, true},
		{registry.StateLanded, false},
		{registry.StateAbandoned, false},
		{registry.State(""), false},
		{registry.State("bogus"), false},
	}
	for _, tt := range tests {
		t.Run(string(tt.state), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.live, tt.state.Live())
		})
	}
}

func TestQueued(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		tasks []registry.Task
		want  []string
	}{
		{
			name: "good ordered by queued time",
			tasks: []registry.Task{
				{ID: "late", State: registry.StateQueued, QueuedAt: base.Add(time.Minute)},
				{ID: "early", State: registry.StateQueued, QueuedAt: base},
			},
			want: []string{"early", "late"},
		},
		{
			name: "good ties broken by id",
			tasks: []registry.Task{
				{ID: "b", State: registry.StateQueued, QueuedAt: base},
				{ID: "a", State: registry.StateQueued, QueuedAt: base},
			},
			want: []string{"a", "b"},
		},
		{
			name: "good other states excluded",
			tasks: []registry.Task{
				{ID: "act", State: registry.StateActive},
				{ID: "q", State: registry.StateQueued, QueuedAt: base},
				{ID: "con", State: registry.StateConflict, QueuedAt: base},
			},
			want: []string{"q"},
		},
		{name: "edge no tasks", tasks: nil, want: nil},
		{name: "edge none queued", tasks: []registry.Task{{ID: "a", State: registry.StateLanded}}, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, q := range registry.Queued(tt.tasks) {
				got = append(got, q.ID)
			}
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("edge input slice is not reordered", func(t *testing.T) {
		t.Parallel()
		in := []registry.Task{
			{ID: "z", State: registry.StateQueued, QueuedAt: base.Add(time.Hour)},
			{ID: "y", State: registry.StateQueued, QueuedAt: base},
		}
		registry.Queued(in)
		assert.Equal(t, "z", in[0].ID)
	})
}

func TestClaims(t *testing.T) {
	t.Parallel()
	tasks := []registry.Task{
		{ID: "a", State: registry.StateActive, Scope: []string{"pkg/a"}},
		{ID: "b", State: registry.StateQueued, Scope: []string{"pkg/b", "cmd"}},
		{ID: "c", State: registry.StateLanded, Scope: []string{"pkg/c"}},
		{ID: "d", State: registry.StateAbandoned, Scope: []string{"pkg/d"}},
		{ID: "e", State: registry.StateRejected, Scope: []string{"pkg/e"}},
	}
	tests := []struct {
		name   string
		except string
		want   []scope.Claim
	}{
		{
			name: "good live tasks only", except: "",
			want: []scope.Claim{
				{Owner: "a", Prefixes: []string{"pkg/a"}},
				{Owner: "b", Prefixes: []string{"pkg/b", "cmd"}},
				{Owner: "e", Prefixes: []string{"pkg/e"}},
			},
		},
		{
			name: "good excludes the asking task", except: "b",
			want: []scope.Claim{
				{Owner: "a", Prefixes: []string{"pkg/a"}},
				{Owner: "e", Prefixes: []string{"pkg/e"}},
			},
		},
		{name: "edge unknown except id", except: "zzz", want: []scope.Claim{
			{Owner: "a", Prefixes: []string{"pkg/a"}},
			{Owner: "b", Prefixes: []string{"pkg/b", "cmd"}},
			{Owner: "e", Prefixes: []string{"pkg/e"}},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, registry.Claims(tasks, tt.except))
		})
	}

	t.Run("edge claim copies the scope", func(t *testing.T) {
		t.Parallel()
		got := registry.Claims(tasks, "")
		got[0].Prefixes[0] = "mutated"
		assert.Equal(t, "pkg/a", tasks[0].Scope[0])
	})
	t.Run("edge no tasks", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, registry.Claims(nil, ""))
	})
}

func TestPinnedBase(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		want  string
		tasks []registry.Task
	}{
		{name: "good: base of a live task", want: "main", tasks: []registry.Task{{ID: "a", State: registry.StateQueued, Base: "main"}}},
		{name: "bad: landed and abandoned tasks do not pin", tasks: []registry.Task{{ID: "a", State: registry.StateLanded, Base: "main"}, {ID: "b", State: registry.StateAbandoned, Base: "main"}}},
		{name: "edge: live task without a base is skipped", want: "dev", tasks: []registry.Task{{ID: "a", State: registry.StateActive}, {ID: "b", State: registry.StateConflict, Base: "dev"}}},
		{name: "edge: no tasks"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, registry.PinnedBase(tt.tasks))
		})
	}
}
