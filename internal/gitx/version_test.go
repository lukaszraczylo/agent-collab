package gitx_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

type stubGit struct {
	err error
	out string
}

func (s stubGit) Run(context.Context, string, ...string) (string, error) { return s.out, s.err }

func TestParseVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		in      string
		want    gitx.Version
		wantErr bool
	}{
		{name: "plain", in: "git version 2.39.5", want: gitx.Version{Major: 2, Minor: 39}},
		{name: "too old 2.40.4", in: "git version 2.40.4", want: gitx.Version{Major: 2, Minor: 40}},
		{name: "too old 2.42.9", in: "git version 2.42.9", want: gitx.Version{Major: 2, Minor: 42}},
		{name: "floor 2.43.0", in: "git version 2.43.0", want: gitx.Version{Major: 2, Minor: 43}},
		{name: "newer", in: "git version 2.47.3", want: gitx.Version{Major: 2, Minor: 47}},
		{name: "apple", in: "git version 2.39.3 (Apple Git-146)", want: gitx.Version{Major: 2, Minor: 39}},
		{name: "windows", in: "git version 2.44.0.windows.1", want: gitx.Version{Major: 2, Minor: 44}},
		{name: "two digit minor", in: "git version 2.100.1", want: gitx.Version{Major: 2, Minor: 100}},
		{name: "empty", in: "", wantErr: true},
		{name: "not git", in: "hg version 6.1", wantErr: true},
		{name: "no minor", in: "git version 2", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := gitx.ParseVersion(tc.in)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestVersionSupported(t *testing.T) {
	t.Parallel()
	tests := []struct {
		v    gitx.Version
		want bool
	}{
		{gitx.Version{Major: 2, Minor: 39}, false},
		{gitx.Version{Major: 2, Minor: 40}, false},
		{gitx.Version{Major: 2, Minor: 42}, false},
		{gitx.Version{Major: 2, Minor: 43}, true},
		{gitx.Version{Major: 2, Minor: 56}, true},
		{gitx.Version{Major: 3, Minor: 0}, true},
		{gitx.Version{Major: 1, Minor: 99}, false},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, tc.v.Supported(), tc.v.String())
	}
	assert.Equal(t, "2.43", gitx.MinVersion().String())
	assert.True(t, gitx.MinVersion().Supported())
}

func TestInstalledVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("real git", func(t *testing.T) {
		t.Parallel()
		r := testrepo.New(t)
		v, err := gitx.InstalledVersion(ctx, r.Git, r.Dir)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, v.Major, gitx.MinMajor)
	})
	t.Run("parsed from the runner", func(t *testing.T) {
		t.Parallel()
		v, err := gitx.InstalledVersion(ctx, stubGit{out: "git version 2.39.3 (Apple Git-146)"}, ".")
		require.NoError(t, err)
		assert.Equal(t, gitx.Version{Major: 2, Minor: 39}, v)
	})
	t.Run("runner failure is wrapped", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("boom")
		_, err := gitx.InstalledVersion(ctx, stubGit{err: boom}, ".")
		require.ErrorIs(t, err, boom)
	})
	t.Run("garbage output", func(t *testing.T) {
		t.Parallel()
		_, err := gitx.InstalledVersion(ctx, stubGit{out: "nonsense"}, ".")
		require.Error(t, err)
	})
}
