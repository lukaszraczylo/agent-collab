package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/config"
)

func TestHandoffLimits(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr string
		warning string
		want    config.HandoffLimits
	}{
		{name: "absent", yaml: "base: main\n"},
		{name: "empty", yaml: "handoff:\n"},
		{name: "zero", yaml: "handoff: {max_spawned: 0, max_offers_per_hour: 0}\n"},
		{name: "set", yaml: "handoff: {max_spawned: 3, max_offers_per_hour: 9}\n",
			want: config.HandoffLimits{MaxSpawned: 3, MaxOffersPerHour: 9}},
		{name: "negative spawns", yaml: "handoff: {max_spawned: -1}\n", wantErr: "handoff.max_spawned"},
		{name: "negative offers", yaml: "handoff: {max_offers_per_hour: -1}\n", wantErr: "handoff.max_offers_per_hour"},
		{name: "not a number", yaml: "handoff: {max_spawned: many}\n", wantErr: ".collab.yaml"},
		{name: "typo", yaml: "handoff: {max_spawn: 1}\n", warning: "handoff.max_spawn"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := config.Parse([]byte(tt.yaml))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, cfg.Handoff)
			if tt.warning == "" {
				assert.Empty(t, cfg.Warnings)
				return
			}
			require.Len(t, cfg.Warnings, 1)
			assert.Contains(t, cfg.Warnings[0], tt.warning)
		})
	}
}
