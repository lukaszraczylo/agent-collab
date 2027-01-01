package hook_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

func TestCheckCommitSeesHiddenSubmodule(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.HiddenSubmodule("vendor/lib", testrepo.LinkSHA("1"))
	wt := e.task(t, "a", registry.StateActive, "pkg/a")
	e.StageGitlink(wt, "vendor/lib", testrepo.LinkSHA("2"))

	d := checkCommit(t, e, wt)

	assert.False(t, d.Allow)
	assert.Contains(t, d.Reason, "vendor/lib")
}
