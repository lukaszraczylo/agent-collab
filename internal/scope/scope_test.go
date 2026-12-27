package scope_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

func TestNormalize(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{name: "good plain", in: "pkg/a", want: "pkg/a"},
		{name: "good trailing slash", in: "pkg/a/", want: "pkg/a"},
		{name: "good dot segments", in: "./pkg//a/./b", want: "pkg/a/b"},
		{name: "good inner dotdot", in: "pkg/../lib", want: "lib"},
		{name: "edge dot is whole repo", in: ".", want: "."},
		{name: "edge dotdot collapses to dot", in: "a/..", want: "."},
		{name: "bad empty", in: "", wantErr: true},
		{name: "bad absolute", in: "/etc/passwd", wantErr: true},
		{name: "bad escape", in: "../x", wantErr: true},
		{name: "bad bare dotdot", in: "..", wantErr: true},
		{name: "bad deep escape", in: "a/../../x", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := scope.Normalize(tt.in)
			if tt.wantErr {
				require.ErrorIs(t, err, scope.ErrInvalidPath)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCoversAndOverlap(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		prefix  string
		p       string
		covers  bool
		overlap bool
	}{
		{name: "good equal", prefix: "pkg/a", p: "pkg/a", covers: true, overlap: true},
		{name: "good child", prefix: "pkg/a", p: "pkg/a/x.go", covers: true, overlap: true},
		{name: "good parent overlaps", prefix: "pkg/a/x.go", p: "pkg/a", covers: false, overlap: true},
		{name: "bad sibling with shared stem", prefix: "pkg/a", p: "pkg/ab", covers: false, overlap: false},
		{name: "bad disjoint", prefix: "pkg/a", p: "cmd", covers: false, overlap: false},
		{name: "edge root covers all", prefix: ".", p: "any/thing", covers: true, overlap: true},
		{name: "edge root covered by nothing else", prefix: "pkg", p: ".", covers: false, overlap: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.covers, scope.Covers(tt.prefix, tt.p))
			assert.Equal(t, tt.overlap, scope.Overlap(tt.prefix, tt.p))
		})
	}
}

func TestAllowed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		p     string
		lists [][]string
		want  bool
	}{
		{name: "good first list", p: "pkg/a/x.go", lists: [][]string{{"pkg/a"}, {"cmd"}}, want: true},
		{name: "good second list", p: "cmd/main.go", lists: [][]string{{"pkg/a"}, {"cmd"}}, want: true},
		{name: "bad uncovered", p: "pkg/ab/x.go", lists: [][]string{{"pkg/a"}}, want: false},
		{name: "edge no lists", p: "x", lists: nil, want: false},
		{name: "edge empty lists", p: "x", lists: [][]string{nil, {}}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, scope.Allowed(tt.p, tt.lists...))
		})
	}
}

func TestClashes(t *testing.T) {
	t.Parallel()
	held := []scope.Claim{
		{Owner: "b", Prefixes: []string{"pkg/b", "CHANGELOG.md"}},
		{Owner: "a", Prefixes: []string{"pkg/a"}},
	}
	tests := []struct {
		name   string
		want   []string
		held   []scope.Claim
		shared []string
		out    []scope.Clash
	}{
		{
			name: "good no clash", want: []string{"pkg/c"}, held: held,
			out: nil,
		},
		{
			name: "bad child of held", want: []string{"pkg/a/x.go"}, held: held,
			out: []scope.Clash{{Prefix: "pkg/a/x.go", Other: "a", OtherPrefix: "pkg/a"}},
		},
		{
			name: "bad parent of held", want: []string{"pkg"}, held: held,
			out: []scope.Clash{
				{Prefix: "pkg", Other: "a", OtherPrefix: "pkg/a"},
				{Prefix: "pkg", Other: "b", OtherPrefix: "pkg/b"},
			},
		},
		{
			name: "edge sibling stem is no clash", want: []string{"pkg/ab"}, held: held,
			out: nil,
		},
		{
			name: "bad case-only difference clashes", want: []string{"PKG/A/x.go"}, held: held,
			out: []scope.Clash{{Prefix: "PKG/A/x.go", Other: "a", OtherPrefix: "pkg/a"}},
		},
		{
			name: "edge shared wanted is ignored", want: []string{"CHANGELOG.md"}, held: held,
			shared: []string{"CHANGELOG.md"}, out: nil,
		},
		{
			name: "edge shared held is ignored", want: []string{"CHANGELOG.md", "pkg/c"}, held: held,
			shared: []string{"CHANGELOG.md"}, out: nil,
		},
		{
			name: "edge shared directory covers held", want: []string{"docs"},
			held:   []scope.Claim{{Owner: "x", Prefixes: []string{"docs/api"}}},
			shared: []string{"docs"}, out: nil,
		},
		{
			name: "edge root clashes with everything not shared", want: []string{"."}, held: held,
			shared: []string{"CHANGELOG.md"},
			out: []scope.Clash{
				{Prefix: ".", Other: "a", OtherPrefix: "pkg/a"},
				{Prefix: ".", Other: "b", OtherPrefix: "pkg/b"},
			},
		},
		{name: "edge nothing held", want: []string{"pkg"}, held: nil, out: nil},
		{name: "edge nothing wanted", want: nil, held: held, out: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.out, scope.Clashes(tt.want, tt.held, tt.shared))
		})
	}
}

func TestAllowedFold(t *testing.T) {
	t.Parallel()
	assert.True(t, scope.AllowedFold("PKG/A/x.go", []string{"pkg/a"}))
	assert.True(t, scope.AllowedFold("deploy", []string{"Deploy"}))
	assert.False(t, scope.AllowedFold("pkg/ab", []string{"PKG/A"}))
	assert.False(t, scope.AllowedFold("x", nil, []string{}))
}
