package diffx_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/diffx"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

func TestParseGitlinkAndBinary(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		patch string
		want  []diffx.File
	}{
		{
			name: "good gitlink bump marks the index line mode",
			patch: "diff --git a/sub b/sub\nindex 1111111..2222222 160000\n--- a/sub\n+++ b/sub\n" +
				"@@ -1 +1 @@\n-Subproject commit 1111111\n+Subproject commit 2222222\n",
			want: []diffx.File{{Path: "sub", Gitlink: true, Hunks: []diffx.Hunk{
				{OldStart: 1, OldCount: 1, NewStart: 1, NewCount: 1, Added: []string{"Subproject commit 2222222"}}}}},
		},
		{
			name:  "good added gitlink",
			patch: "diff --git a/sub b/sub\nnew file mode 160000\nindex 0000000..2222222\n--- /dev/null\n+++ b/sub\n@@ -0,0 +1 @@\n+Subproject commit 2222222\n",
			want: []diffx.File{{Path: "sub", Added: true, Gitlink: true, Hunks: []diffx.Hunk{
				{NewStart: 1, NewCount: 1, Added: []string{"Subproject commit 2222222"}}}}},
		},
		{
			name:  "good deleted gitlink",
			patch: "diff --git a/sub b/sub\ndeleted file mode 160000\nindex 2222222..0000000\n--- a/sub\n+++ /dev/null\n@@ -1 +0,0 @@\n-Subproject commit 2222222\n",
			want: []diffx.File{{Path: "sub", Deleted: true, Gitlink: true, Hunks: []diffx.Hunk{
				{OldStart: 1, OldCount: 1}}}},
		},
		{
			name:  "edge a regular file that prints a subproject line is no gitlink",
			patch: "diff --git a/f b/f\nindex 1..2 100644\n--- a/f\n+++ b/f\n@@ -1 +1 @@\n-x\n+Subproject commit 2222222\n",
			want: []diffx.File{{Path: "f", Hunks: []diffx.Hunk{
				{OldStart: 1, OldCount: 1, NewStart: 1, NewCount: 1, Added: []string{"Subproject commit 2222222"}}}}},
		},
		{
			name:  "edge symlink is no gitlink",
			patch: "diff --git a/l b/l\nindex 1..2 120000\n--- a/l\n+++ b/l\n@@ -1 +1 @@\n-one\n\\ No newline at end of file\n+two\n\\ No newline at end of file\n",
			want: []diffx.File{{Path: "l", Hunks: []diffx.Hunk{
				{OldStart: 1, OldCount: 1, NewStart: 1, NewCount: 1, Added: []string{"two"}}}}},
		},
		{
			name:  "good NUL inside an added line marks the file binary",
			patch: "diff --git a/b b/b\nindex 1..2 100644\n--- a/b\n+++ b/b\n@@ -1 +1 @@\n-x\n+a\x00b\n",
			want: []diffx.File{{Path: "b", Binary: true, Hunks: []diffx.Hunk{
				{OldStart: 1, OldCount: 1, NewStart: 1, NewCount: 1, Added: []string{"a\x00b"}}}}},
		},
		{
			name:  "good NUL inside a removed line marks the file binary",
			patch: "diff --git a/b b/b\nindex 1..2 100644\n--- a/b\n+++ b/b\n@@ -1 +1 @@\n-a\x00b\n+x\n",
			want: []diffx.File{{Path: "b", Binary: true, Hunks: []diffx.Hunk{
				{OldStart: 1, OldCount: 1, NewStart: 1, NewCount: 1, Added: []string{"x"}}}}},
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
}

func TestParseRenames(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		patch string
		want  []diffx.File
	}{
		{
			name:  "good pure rename has no hunks",
			patch: "diff --git a/old.txt b/new.txt\nsimilarity index 100%\nrename from old.txt\nrename to new.txt\n",
			want:  []diffx.File{{Path: "new.txt", OldPath: "old.txt"}},
		},
		{
			name: "good rename with edits",
			patch: "diff --git a/old b/new\nsimilarity index 80%\nrename from old\nrename to new\nindex 1..2 100644\n--- a/old\n+++ b/new\n" +
				"@@ -2 +2 @@\n-a\n+b\n",
			want: []diffx.File{{Path: "new", OldPath: "old", Hunks: []diffx.Hunk{
				{OldStart: 2, OldCount: 1, NewStart: 2, NewCount: 1, Added: []string{"b"}}}}},
		},
		{
			name:  "edge rename with spaces",
			patch: "diff --git a/a dir/x y b/b dir/z w\nsimilarity index 100%\nrename from a dir/x y\nrename to b dir/z w\n",
			want:  []diffx.File{{Path: "b dir/z w", OldPath: "a dir/x y"}},
		},
		{
			name:  "edge quoted rename names",
			patch: "diff --git \"a/q\\\"x\" \"b/q\\\"y\"\nsimilarity index 100%\nrename from \"q\\\"x\"\nrename to \"q\\\"y\"\n",
			want:  []diffx.File{{Path: "q\"y", OldPath: "q\"x"}},
		},
		{
			name: "good a plain file after a rename",
			patch: "diff --git a/o b/n\nsimilarity index 100%\nrename from o\nrename to n\n" +
				"diff --git a/f b/f\n--- a/f\n+++ b/f\n@@ -1 +1 @@\n-a\n+b\n",
			want: []diffx.File{{Path: "n", OldPath: "o"}, {Path: "f", Hunks: []diffx.Hunk{
				{OldStart: 1, OldCount: 1, NewStart: 1, NewCount: 1, Added: []string{"b"}}}}},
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
	t.Run("bad differing header paths without rename lines", func(t *testing.T) {
		t.Parallel()
		_, err := diffx.Parse("diff --git a/o b/n\nindex 1..2 100644\n")
		require.ErrorIs(t, err, diffx.ErrMalformed)
	})
	t.Run("bad rename from without rename to", func(t *testing.T) {
		t.Parallel()
		_, err := diffx.Parse("diff --git a/o b/n\nrename from o\n")
		require.ErrorIs(t, err, diffx.ErrMalformed)
	})
}

func TestDiffIgnoresWorktreeAttributes(t *testing.T) {
	t.Parallel()
	attrs := []struct{ name, base, head string }{
		{name: "head adds -diff", head: "f.txt -diff\n"},
		{name: "head adds binary", head: "f.txt binary\n"},
		{name: "base has -diff", base: "f.txt -diff\n"},
		{name: "base has binary", base: "f.txt binary\n"},
	}
	for _, tt := range attrs {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := testrepo.New(t)
			r.Write("f.txt", "one\ntwo\n")
			paths := []string{"f.txt"}
			if tt.base != "" {
				r.Write(".gitattributes", tt.base)
				paths = append(paths, ".gitattributes")
			}
			base := r.Commit("base", paths...)
			r.Write("f.txt", "one\nTWO\n")
			paths = []string{"f.txt"}
			if tt.head != "" {
				r.Write(".gitattributes", tt.head)
				paths = append(paths, ".gitattributes")
			}
			head := r.Commit("head", paths...)
			files, err := diffx.Diff(context.Background(), r.Git, r.Dir, base, head)
			require.NoError(t, err)
			var got *diffx.File
			for i := range files {
				if files[i].Path == "f.txt" {
					got = &files[i]
				}
			}
			require.NotNil(t, got)
			assert.False(t, got.Binary)
			require.Len(t, got.Hunks, 1)
			assert.Equal(t, []string{"TWO"}, got.Hunks[0].Added)
		})
	}
	t.Run("good a file with NUL bytes is binary whatever the attributes say", func(t *testing.T) {
		t.Parallel()
		r := testrepo.New(t)
		r.Write("b.bin", "a\x00b\n")
		base := r.Commit("base", "b.bin")
		r.Write("b.bin", "a\x00c\n")
		head := r.Commit("head", "b.bin")
		files, err := diffx.Diff(context.Background(), r.Git, r.Dir, base, head)
		require.NoError(t, err)
		require.Len(t, files, 1)
		assert.True(t, files[0].Binary)
	})
}

func TestDiffRenames(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	const body = "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\n"
	r.Write("old name.txt", body)
	base := r.Commit("base", "old name.txt")
	r.Run("mv", "old name.txt", "new name.txt")
	r.Write("new name.txt", "l1\nl2\nL3\nl4\nl5\nl6\nl7\nl8\n")
	r.Run("add", "-A")
	r.Run("commit", "-q", "-m", "rename")
	head := r.Run("rev-parse", "HEAD")

	plain, err := diffx.Diff(context.Background(), r.Git, r.Dir, base, head)
	require.NoError(t, err)
	assert.Len(t, plain, 2, "Diff keeps reporting a rename as delete plus add")

	files, err := diffx.DiffRenames(context.Background(), r.Git, r.Dir, base, head)
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "new name.txt", files[0].Path)
	assert.Equal(t, "old name.txt", files[0].OldPath)
	require.Len(t, files[0].Hunks, 1)
	assert.Equal(t, 3, files[0].Hunks[0].OldStart)
	assert.Equal(t, []string{"L3"}, files[0].Hunks[0].Added)
}
