package guard_test

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestRevertGuardWithSignedBaseAndShowSignature(t *testing.T) {
	t.Parallel()
	s := newScenario(t, map[string]string{"F": baseFile})
	key := filepath.Join(t.TempDir(), "key")
	out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput() // #nosec G204 -- fixed binary
	require.NoError(t, err, string(out))
	for name, value := range map[string]string{
		"gpg.format": "ssh", "user.signingkey": key, "commit.gpgsign": "true", "log.showSignature": "true",
	} {
		s.repo.Run("config", name, value)
	}
	s.land("feat: A adds a file", map[string]string{"G": "g\n"})

	got := s.run(t, registry.Task{}, &config.Config{}, map[string]string{"H": "h\n"})

	assert.Empty(t, got)
}
