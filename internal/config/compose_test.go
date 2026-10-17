package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestComposeConfig_CommandArgs(t *testing.T) {
	tests := []struct {
		name string
		c    ComposeConfig
		want []string
	}{
		{
			name: "single file",
			c:    ComposeConfig{Files: []string{"dc.yaml"}, Service: "vllm"},
			want: []string{"docker", "compose", "-f", "dc.yaml", "up", "vllm"},
		},
		{
			name: "every file gets its own -f, in order",
			c:    ComposeConfig{Files: []string{"a.yaml", "b.yaml"}, Service: "vllm"},
			want: []string{"docker", "compose", "-f", "a.yaml", "-f", "b.yaml", "up", "vllm"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.c.CommandArgs())
		})
	}
}

func TestComposeConfig_StopArgs(t *testing.T) {
	c := ComposeConfig{Files: []string{"a.yaml"}, Service: "vllm"}

	assert.Equal(t, []string{"docker", "compose", "-f", "a.yaml", "stop", "vllm"}, c.StopArgs())
	// the append in StopArgs must not leak into a later CommandArgs call
	assert.Equal(t, []string{"docker", "compose", "-f", "a.yaml", "up", "vllm"}, c.CommandArgs())
}
