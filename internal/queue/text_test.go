package queue

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCapHead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in, want string
		n              int
	}{
		{"short unchanged", "abc", "abc", 8},
		{"exact", "abc", "abc", 3},
		{"cut", "abcdef", "abc", 3},
		{"empty", "", "", 3},
		{"does not split a rune", "aé", "a", 2},
		{"zero", "abc", "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, capHead(tc.in, tc.n))
		})
	}
}

func TestCapTail(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in, want string
		n              int
	}{
		{"short unchanged", "abc", "abc", 8},
		{"cut", "abcdef", "def", 3},
		{"empty", "", "", 3},
		{"does not split a rune", "éa", "a", 2},
		{"zero", "abc", "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, capTail(tc.in, tc.n))
		})
	}
}

func TestSplitNUL(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"a b", "c"}, splitNUL("a b\x00c\x00"))
	assert.Empty(t, splitNUL(""))
}

func TestCovers(t *testing.T) {
	t.Parallel()
	assert.True(t, covers("gen.txt", "gen.txt"))
	assert.True(t, covers("gen/", "gen/a/b.txt"))
	assert.True(t, covers("gen", "gen/a.txt"))
	assert.False(t, covers("gen", "gentle.txt"))
	assert.False(t, covers("gen.txt", "other.txt"))
}
