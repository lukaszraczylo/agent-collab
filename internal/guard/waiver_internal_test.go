package guard

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestApplyWaiverAmbiguousPrefix(t *testing.T) {
	t.Parallel()
	one := "abcdef1" + strings.Repeat("0", 33)
	two := "abcdef1" + strings.Repeat("f", 33)
	three := "1234567" + strings.Repeat("a", 33)
	window := map[string]string{one: "first", two: "second", three: "third"}
	waiver := func(commit string) []registry.Supersede {
		return []registry.Supersede{{Commit: commit, Path: "F", Reason: "why"}}
	}
	tests := []struct {
		name        string
		commit      string
		finding     string
		wantListing []string
		wantWaived  bool
		wantAmbig   bool
	}{
		{name: "bad prefix shared by two window commits waives none", commit: one[:7], finding: one,
			wantAmbig: true, wantListing: []string{one[:12], two[:12]}},
		{name: "bad the other commit of the pair is not waived either", commit: two[:7], finding: two,
			wantAmbig: true, wantListing: []string{one[:12], two[:12]}},
		{name: "good a longer prefix tells the pair apart", commit: one[:8], finding: one, wantWaived: true},
		{name: "good the full sha is never ambiguous", commit: two, finding: two, wantWaived: true},
		{name: "good a unique seven-hex prefix", commit: three[:7], finding: three, wantWaived: true},
		{name: "bad uppercase prefix still counts as ambiguous", commit: strings.ToUpper(one[:7]), finding: one,
			wantAmbig: true, wantListing: []string{one[:12], two[:12]}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := check.Finding{Path: "F", Commit: tt.finding, Detail: "removes 1 line(s)"}
			applyWaiver(&f, window, waiver(tt.commit))
			assert.Equal(t, tt.wantWaived, f.Waived)
			if tt.wantAmbig {
				assert.Contains(t, f.Detail, "ambiguous")
				for _, sha := range tt.wantListing {
					assert.Contains(t, f.Detail, sha)
				}
				assert.NotContains(t, f.Detail, three[:12])
				assert.Empty(t, f.Reason)
				return
			}
			assert.NotContains(t, f.Detail, "ambiguous")
		})
	}
	t.Run("good a later unambiguous waiver still applies", func(t *testing.T) {
		t.Parallel()
		f := check.Finding{Path: "F", Commit: one, Detail: "d"}
		applyWaiver(&f, window, []registry.Supersede{
			{Commit: one[:7], Path: "F", Reason: "ambiguous"},
			{Commit: one[:9], Path: "F", Reason: "exact"},
		})
		assert.True(t, f.Waived)
		assert.Equal(t, "exact", f.Reason)
		assert.NotContains(t, f.Detail, "ambiguous")
	})
}
