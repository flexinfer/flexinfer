package runtime

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestApplyLoRAConfigMaxLoras(t *testing.T) {
	cases := []struct {
		name   string
		config map[string]any
		count  int
		want   int
	}{
		{name: "one adapter, no explicit value: one slot", config: nil, count: 1, want: 1},
		{name: "three adapters: three slots", config: map[string]any{}, count: 3, want: 3},
		{name: "explicit JSON number wins", config: map[string]any{"maxLoras": float64(4)}, count: 1, want: 4},
		{name: "explicit below the count wins", config: map[string]any{"maxLoras": 1}, count: 3, want: 1},
		{name: "explicit quoted number wins", config: map[string]any{"maxLoras": "2"}, count: 1, want: 2},
		{name: "explicit json.Number wins", config: map[string]any{"maxLoras": json.Number("6")}, count: 1, want: 6},
		{name: "zero falls back to the count", config: map[string]any{"maxLoras": 0}, count: 2, want: 2},
		{name: "fraction falls back to the count", config: map[string]any{"maxLoras": 1.5}, count: 2, want: 2},
		{name: "garbage falls back to the count", config: map[string]any{"maxLoras": "many"}, count: 2, want: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ApplyLoRAConfig(tc.config, tc.count, 32)
			assert.Equal(t, true, got["enableLora"])
			assert.Equal(t, tc.want, got["maxLoras"])
			assert.Equal(t, 32, got["maxLoraRank"])
		})
	}
}

func TestApplyLoRAConfigNoAdaptersLeavesConfig(t *testing.T) {
	config := map[string]any{"maxLoras": 3}
	got := ApplyLoRAConfig(config, 0, 32)
	assert.Equal(t, map[string]any{"maxLoras": 3}, got)
	assert.NotContains(t, got, "enableLora")
}
