package loadavg

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		parse   func(string) (float64, error)
		name    string
		in      string
		want    float64
		wantErr bool
	}{
		{name: "proc", parse: parseProc, in: "0.52 0.58 0.59 1/467 12345\n", want: 0.52},
		{name: "proc empty", parse: parseProc, in: "  \n", wantErr: true},
		{name: "proc garbage", parse: parseProc, in: "busy 1 2", wantErr: true},
		{name: "proc negative", parse: parseProc, in: "-1.0 0 0", wantErr: true},
		{name: "sysctl", parse: parseSysctl, in: "{ 1.23 1.45 1.67 }\n", want: 1.23},
		{name: "sysctl tight braces", parse: parseSysctl, in: "{3.5 1 1}", want: 3.5},
		{name: "sysctl empty braces", parse: parseSysctl, in: "{ }", wantErr: true},
		{name: "sysctl garbage", parse: parseSysctl, in: "{ x y z }", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.parse(tc.in)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.InDelta(t, tc.want, got, 1e-9)
		})
	}
}

func TestOneOnThisHost(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no load average source on " + runtime.GOOS)
	}
	got, err := One()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, got, 0.0)
}
