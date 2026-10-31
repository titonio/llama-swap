//go:build windows

package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"gopkg.in/yaml.v3"
)

func TestConfig_SanitizeCommand(t *testing.T) {
	// does not support single quoted strings like in config_posix_test.go
	args, err := SanitizeCommand(`python model1.py \

	-a "double quotes" \
	-s
	--arg3 123 \

	   # comment 2
	--arg4 '"string in string"'



	# this will get stripped out as well as the white space above
	-c "'single quoted'"
	`)
	assert.NoError(t, err)
	assert.Equal(t, []string{
		"python", "model1.py",
		"-a", "double quotes",
		"-s",
		"--arg3", "123",
		"--arg4", "'string in string'", // this is a little weird but the lexer says so...?
		"-c", `'single quoted'`,
	}, args)

	// Test an empty command
	args, err = SanitizeCommand("")
	assert.Error(t, err)
	assert.Nil(t, args)
}

// Only the Windows specific defaults are checked here; the rest of the
// defaulting is platform independent and covered by
// TestConfig_DefaultValuesPosix in the Linux CI.
func TestConfig_DefaultValuesWindows(t *testing.T) {
	content := `
models:
  model1:
    cmd: path/to/cmd --port ${PORT}
`

	config, err := LoadConfigFromReader(strings.NewReader(content))
	assert.NoError(t, err)

	model1, exists := config.Models["model1"]
	if assert.True(t, exists, "model1 should exist") && assert.NotNil(t, model1) {
		assert.Equal(t, "taskkill /f /t /pid ${PID}", model1.CmdStop)
	}
}

func TestConfig_ModelConfigCmdStopDefaultSkippedForCompose(t *testing.T) {
	var plain ModelConfig
	assert.NoError(t, yaml.Unmarshal([]byte("cmd: foo"), &plain))
	assert.Equal(t, "taskkill /f /t /pid ${PID}", plain.CmdStop)

	var compose ModelConfig
	assert.NoError(t, yaml.Unmarshal([]byte("compose:\n  files: [a.yaml]\n  service: vllm"), &compose))
	assert.Equal(t, "", compose.CmdStop)
}

func TestConfig_ComposeModelCmdStopDerivedOnWindows(t *testing.T) {
	content := `
models:
  vllm:
    compose:
      files: [a.yaml]
      service: vllm
`

	config, err := LoadConfigFromReader(strings.NewReader(content))
	assert.NoError(t, err)

	model, exists := config.Models["vllm"]
	if assert.True(t, exists, "vllm should exist") {
		assert.Equal(t, "docker compose -f a.yaml stop vllm", model.CmdStop,
			"windows has no SIGTERM to forward into compose, so the service is stopped explicitly")
	}
}
