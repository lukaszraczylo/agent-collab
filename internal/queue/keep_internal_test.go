package queue

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCopyTree(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "src")
	require.NoError(t, os.MkdirAll(filepath.Join(src, "sub"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(src, "sub", "f.txt"), []byte("data\n"), 0o600))
	require.NoError(t, os.Symlink("sub/f.txt", filepath.Join(src, "link")))
	dst := filepath.Join(t.TempDir(), "dst")

	require.NoError(t, copyTree(src, dst))

	got, err := os.ReadFile(filepath.Join(dst, "sub", "f.txt")) // #nosec G304 -- test temp dir
	require.NoError(t, err)
	assert.Equal(t, "data\n", string(got))
	info, err := os.Stat(filepath.Join(dst, "sub", "f.txt"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	link, err := os.Readlink(filepath.Join(dst, "link"))
	require.NoError(t, err)
	assert.Equal(t, "sub/f.txt", link)
}

func TestCopyTreeDoesNotFollowSymlinks(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("s\n"), 0o600))
	root := t.TempDir()
	nested := filepath.Join(root, "nested")
	require.NoError(t, os.MkdirAll(nested, 0o750))
	require.NoError(t, os.Symlink(outside, filepath.Join(nested, "dirlink")))
	rootLink := filepath.Join(root, "rootlink")
	require.NoError(t, os.Symlink(outside, rootLink))

	for _, src := range []string{nested, rootLink} {
		dst := filepath.Join(t.TempDir(), "dst")

		require.NoError(t, copyTree(src, dst))

		link := dst
		if src == nested {
			link = filepath.Join(dst, "dirlink")
		}
		info, err := os.Lstat(link)
		require.NoError(t, err)
		assert.NotZero(t, info.Mode()&os.ModeSymlink, "%s must stay a link", link)
	}
	assert.FileExists(t, filepath.Join(outside, "secret.txt"))
}
