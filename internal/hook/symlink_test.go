package hook_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestCheckWriteFollowsDanglingSymlink(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		target string
		allow  bool
	}{
		{name: "bad relative link out of scope", target: "../../cmd/new.go"},
		{name: "good link inside scope", target: "new.go", allow: true},
		{name: "bad link through a missing directory", target: "gone/../../../cmd/new.go"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			wt := e.task(t, "a", registry.StateActive, "pkg/a")
			require.NoError(t, os.MkdirAll(filepath.Join(wt, "pkg", "a"), dirMode))
			link := filepath.Join(wt, "pkg", "a", "link")
			require.NoError(t, os.Symlink(tc.target, link))
			d := checkWrite(t, e, link)
			assert.Equal(t, tc.allow, d.Allow, d.Reason)
		})
	}
}
