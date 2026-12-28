package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCloseIdleAfter(t *testing.T) {
	c, err := Parse([]byte("handoff: {close_idle_after: 30m}\n"))
	require.NoError(t, err)
	assert.Equal(t, 30*time.Minute, c.Handoff.CloseIdleAfter)

	for _, v := range []string{"30s", "-1m"} {
		_, err = Parse([]byte("handoff: {close_idle_after: " + v + "}\n"))
		assert.ErrorContains(t, err, "close_idle_after", v)
	}
}
