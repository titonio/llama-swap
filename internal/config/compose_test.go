package config

import (
	"strings"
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

func TestComposeProjectName(t *testing.T) {
	t.Run("ids compose accepts are used as is", func(t *testing.T) {
		assert.Equal(t, "llama-swap-vllm", composeProjectName("vllm"))
		assert.Equal(t, "llama-swap-qwen3_8b-2", composeProjectName("qwen3_8b-2"))
	})

	t.Run("ids compose rejects are sanitized with a hash suffix", func(t *testing.T) {
		got := composeProjectName("Qwen/Qwen3-8B")
		assert.True(t, strings.HasPrefix(got, "llama-swap-qwen-qwen3-8b-"), got)
		assert.Regexp(t, `^[a-z0-9][a-z0-9_-]*$`, got)
		assert.Len(t, got, len("llama-swap-qwen-qwen3-8b-")+8)
	})

	t.Run("models whose ids sanitize alike never share a project", func(t *testing.T) {
		assert.NotEqual(t, composeProjectName("Qwen"), composeProjectName("qwen"))
		assert.NotEqual(t, composeProjectName("a/b"), composeProjectName("a-b"))
		assert.Equal(t, composeProjectName("a/b"), composeProjectName("a/b"))
	})

	t.Run("long ids stay within the compose limit", func(t *testing.T) {
		long := strings.Repeat("a", 80)
		got := composeProjectName(long)
		assert.LessOrEqual(t, len(got), 63)
		assert.NotEqual(t, got, composeProjectName(long+"b"))
	})
}

func TestEnvContainsKey(t *testing.T) {
	env := []string{"A=1", "LLAMA_SWAP_PORT=5800"}

	assert.True(t, envContainsKey(env, "LLAMA_SWAP_PORT"))
	assert.False(t, envContainsKey(env, "COMPOSE_PROJECT_NAME"))
	assert.False(t, envContainsKey(nil, "A"))
}

func TestConfig_ComposeModel(t *testing.T) {
	const content = `
startPort: 5800
models:
  vllm:
    compose:
      files: [dc-compose.yaml, dc-compose.gpu.yaml]
      service: vllm
`

	load := func(t *testing.T, content string) ModelConfig {
		t.Helper()
		config, err := LoadConfigFromReader(strings.NewReader(content))
		if !assert.NoError(t, err) {
			t.Fatalf("Failed to load config: %v", err)
		}
		if !assert.Contains(t, config.Models, "vllm") {
			t.Fatalf("model vllm missing from loaded config")
		}
		return config.Models["vllm"]
	}

	t.Run("compose becomes the start command", func(t *testing.T) {
		model := load(t, content)

		assert.Equal(t,
			[]string{"docker", "compose", "-f", "dc-compose.yaml", "-f", "dc-compose.gpu.yaml", "up", "vllm"},
			model.CommandArgs)
		assert.Equal(t, "docker compose -f dc-compose.yaml -f dc-compose.gpu.yaml up vllm", model.Cmd)

		args, err := model.SanitizedCommand()
		assert.NoError(t, err)
		assert.Equal(t, model.CommandArgs, args)
	})

	t.Run("the allocated port and project name reach the compose file", func(t *testing.T) {
		model := load(t, content)

		assert.Equal(t, "http://localhost:5800", model.Proxy)
		assert.Contains(t, model.Env, "LLAMA_SWAP_PORT=5800")
		assert.Contains(t, model.Env, "COMPOSE_PROJECT_NAME=llama-swap-vllm")
	})

	t.Run("a user set variable wins over the default", func(t *testing.T) {
		model := load(t, `
models:
  vllm:
    compose:
      files: [dc.yaml]
      service: vllm
    env:
      - LLAMA_SWAP_PORT=9999
      - COMPOSE_PROJECT_NAME=mine
`)

		assert.Equal(t, []string{"LLAMA_SWAP_PORT=9999", "COMPOSE_PROJECT_NAME=mine"}, model.Env)
	})

	t.Run("an explicit proxy still exports a port", func(t *testing.T) {
		model := load(t, `
models:
  vllm:
    compose:
      files: [dc.yaml]
      service: vllm
    proxy: "http://localhost:9999"
`)

		assert.Equal(t, "http://localhost:9999", model.Proxy)
		assert.Contains(t, model.Env, "LLAMA_SWAP_PORT=5800")
	})

	t.Run("cmd and compose are mutually exclusive", func(t *testing.T) {
		_, err := LoadConfigFromReader(strings.NewReader(`
models:
  vllm:
    cmd: llama-server --port ${PORT}
    compose:
      files: [dc.yaml]
      service: vllm
`))
		assert.ErrorContains(t, err, "model vllm: compose and cmd are mutually exclusive")
	})

	t.Run("cmdStop and compose are mutually exclusive", func(t *testing.T) {
		_, err := LoadConfigFromReader(strings.NewReader(`
models:
  vllm:
    compose:
      files: [dc.yaml]
      service: vllm
    cmdStop: docker compose stop vllm
`))
		assert.ErrorContains(t, err, "model vllm: compose and cmdStop are mutually exclusive")
	})

	t.Run("files are required", func(t *testing.T) {
		_, err := LoadConfigFromReader(strings.NewReader(`
models:
  vllm:
    compose:
      service: vllm
`))
		assert.ErrorContains(t, err, "model vllm: compose.files is required")
	})

	t.Run("service is required", func(t *testing.T) {
		_, err := LoadConfigFromReader(strings.NewReader(`
models:
  vllm:
    compose:
      files: [dc.yaml]
`))
		assert.ErrorContains(t, err, "model vllm: compose.service is required")
	})

	t.Run("a service named like a flag is rejected", func(t *testing.T) {
		_, err := LoadConfigFromReader(strings.NewReader(`
models:
  vllm:
    compose:
      files: [dc.yaml]
      service: "-d"
`))
		assert.ErrorContains(t, err, "would reach docker compose as a flag")
	})

	t.Run("a blank file entry is rejected", func(t *testing.T) {
		_, err := LoadConfigFromReader(strings.NewReader(`
models:
  vllm:
    compose:
      files: ["dc.yaml", "  "]
      service: vllm
`))
		assert.ErrorContains(t, err, "model vllm: compose.files[1] is empty")
	})
}
