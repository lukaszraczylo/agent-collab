package diffx_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/diffx"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

func TestParse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		patch string
		want  []diffx.File
	}{
		{name: "edge empty patch", patch: "", want: nil},
		{
			name: "good modify with two hunks and default counts",
			patch: "diff --git a/f b/f\nindex 1..2 100644\n--- a/f\n+++ b/f\n" +
				"@@ -2 +2 @@\n-two\n+TWO\n" +
				"@@ -5,2 +5,0 @@\n-five\n-six\n",
			want: []diffx.File{{Path: "f", Hunks: []diffx.Hunk{
				{OldStart: 2, OldCount: 1, NewStart: 2, NewCount: 1, Added: []string{"TWO"}},
				{OldStart: 5, OldCount: 2, NewStart: 5, NewCount: 0},
			}}},
		},
		{
			name: "good deleted line that looks like a header",
			patch: "diff --git a/f b/f\n--- a/f\n+++ b/f\n@@ -1,2 +1 @@\n--- a/x\n-y\n+z\n" +
				"diff --git a/g b/g\n--- a/g\n+++ b/g\n@@ -1 +1 @@\n-a\n+b\n",
			want: []diffx.File{
				{Path: "f", Hunks: []diffx.Hunk{{OldStart: 1, OldCount: 2, NewStart: 1, NewCount: 1, Added: []string{"z"}}}},
				{Path: "g", Hunks: []diffx.Hunk{{OldStart: 1, OldCount: 1, NewStart: 1, NewCount: 1, Added: []string{"b"}}}},
			},
		},
		{
			name:  "good added and deleted files",
			patch: "diff --git a/n b/n\nnew file mode 100644\n--- /dev/null\n+++ b/n\n@@ -0,0 +1 @@\n+hi\ndiff --git a/d b/d\ndeleted file mode 100644\n--- a/d\n+++ /dev/null\n@@ -1 +0,0 @@\n-bye\n",
			want: []diffx.File{
				{Path: "n", Added: true, Hunks: []diffx.Hunk{{OldStart: 0, OldCount: 0, NewStart: 1, NewCount: 1, Added: []string{"hi"}}}},
				{Path: "d", Deleted: true, Hunks: []diffx.Hunk{{OldStart: 1, OldCount: 1, NewStart: 0, NewCount: 0}}},
			},
		},
		{
			name:  "edge path with space",
			patch: "diff --git a/a b.txt b/a b.txt\n--- a/a b.txt\t\n+++ b/a b.txt\t\n@@ -1 +1 @@\n-x\n+y\n",
			want:  []diffx.File{{Path: "a b.txt", Hunks: []diffx.Hunk{{OldStart: 1, OldCount: 1, NewStart: 1, NewCount: 1, Added: []string{"y"}}}}},
		},
		{
			name:  "edge quoted path",
			patch: "diff --git \"a/q\\\"x\" \"b/q\\\"x\"\nBinary files \"a/q\\\"x\" and \"b/q\\\"x\" differ\n",
			want:  []diffx.File{{Path: "q\"x", Binary: true}},
		},
		{
			name:  "edge binary and empty new file",
			patch: "diff --git a/b.bin b/b.bin\nindex 1..2 100644\nBinary files a/b.bin and b/b.bin differ\ndiff --git a/e b/e\nnew file mode 100644\nindex 0000000..e69de29\n",
			want:  []diffx.File{{Path: "b.bin", Binary: true}, {Path: "e", Added: true}},
		},
		{
			name:  "edge no newline marker",
			patch: "diff --git a/f b/f\n--- a/f\n+++ b/f\n@@ -1 +1 @@\n-a\n\\ No newline at end of file\n+b\n\\ No newline at end of file\n",
			want:  []diffx.File{{Path: "f", Hunks: []diffx.Hunk{{OldStart: 1, OldCount: 1, NewStart: 1, NewCount: 1, Added: []string{"b"}}}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := diffx.Parse(tt.patch)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
	t.Run("bad malformed hunk header", func(t *testing.T) {
		t.Parallel()
		_, err := diffx.Parse("diff --git a/f b/f\n@@ nonsense @@\n")
		require.ErrorIs(t, err, diffx.ErrMalformed)
	})
	t.Run("bad hunk before file header", func(t *testing.T) {
		t.Parallel()
		_, err := diffx.Parse("@@ -1 +1 @@\n-a\n+b\n")
		require.ErrorIs(t, err, diffx.ErrMalformed)
	})
}

func TestDiffAndNames(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	base := r.Run("rev-parse", "HEAD")
	r.Write("dir/ü file.txt", "one\n")
	r.Write("README.md", "changed\n")
	r.Commit("c", "dir/ü file.txt", "README.md")
	head := r.Run("rev-parse", "HEAD")

	files, err := diffx.Diff(context.Background(), r.Git, r.Dir, base, head)
	require.NoError(t, err)
	require.Len(t, files, 2)
	assert.Equal(t, "README.md", files[0].Path)
	assert.Equal(t, "dir/ü file.txt", files[1].Path)
	assert.True(t, files[1].Added)

	names, err := diffx.Names(context.Background(), r.Git, r.Dir, base, head)
	require.NoError(t, err)
	assert.Equal(t, []string{"README.md", "dir/ü file.txt"}, names)

	same, err := diffx.Names(context.Background(), r.Git, r.Dir, head, head)
	require.NoError(t, err)
	assert.Empty(t, same)
}
