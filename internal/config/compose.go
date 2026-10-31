package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"runtime"
	"strings"
)

const (
	composeProjectPrefix = "llama-swap-"
	// composeProjectMaxLen is the longest project name docker compose accepts
	composeProjectMaxLen = 63
)

var (
	composeProjectNameChars  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	composeProjectNameUnsafe = regexp.MustCompile(`[^a-z0-9_-]+`)
)

// ComposeConfig describes an inference engine that runs as a service in a
// docker compose project, instead of as a command llama-swap execs itself.
type ComposeConfig struct {
	// Files are the compose files, in -f order. They are passed to the docker
	// compose command line verbatim, so relative paths resolve against
	// llama-swap's working directory, exactly like cmd.
	Files []string `yaml:"files"`

	// Service is the compose service that runs the inference engine.
	Service string `yaml:"service"`
}

// baseArgs returns the docker compose argv shared by start and stop. A fresh
// slice on every call so the append in one caller cannot leak into another.
func (c *ComposeConfig) baseArgs() []string {
	args := make([]string, 0, 4+2*len(c.Files))
	args = append(args, "docker", "compose")
	for _, file := range c.Files {
		args = append(args, "-f", file)
	}
	return args
}

// CommandArgs starts the service attached: the process then lives as long as
// its containers, streams their logs into llama-swap's log view, and exits
// when they stop.
func (c *ComposeConfig) CommandArgs() []string {
	return append(c.baseArgs(), "up", c.Service)
}

// StopArgs stops the service without removing it, so a bind mounted model
// cache survives an unload.
func (c *ComposeConfig) StopArgs() []string {
	return append(c.baseArgs(), "stop", c.Service)
}

// composeProjectName derives the compose project name for a model. Every model
// runs in its own project so two models sharing a compose file cannot start or
// stop each other's containers. Ids compose cannot use are sanitized and
// suffixed with a hash so distinct ids stay distinct.
func composeProjectName(modelID string) string {
	if composeProjectNameChars.MatchString(modelID) && len(composeProjectPrefix)+len(modelID) <= composeProjectMaxLen {
		return composeProjectPrefix + modelID
	}

	sum := sha256.Sum256([]byte(modelID))
	suffix := "-" + hex.EncodeToString(sum[:4])

	name := composeProjectPrefix + composeProjectNameUnsafe.ReplaceAllString(strings.ToLower(modelID), "-")
	name = strings.Trim(name, "-_")
	if len(name)+len(suffix) > composeProjectMaxLen {
		name = name[:composeProjectMaxLen-len(suffix)]
	}
	return name + suffix
}

func envContainsKey(env []string, key string) bool {
	for _, entry := range env {
		if name, _, _ := strings.Cut(entry, "="); name == key {
			return true
		}
	}
	return false
}

// applyComposeModel turns a compose block into the command fields the process
// layer already understands. port is the port the PORT macro allocated to this
// model; it is handed to the compose file so llama-swap owns port assignment.
func applyComposeModel(modelID string, mc *ModelConfig, port int) error {
	c := mc.Compose
	if len(c.Files) == 0 {
		return fmt.Errorf("model %s: compose.files is required", modelID)
	}
	for i, file := range c.Files {
		if strings.TrimSpace(file) == "" {
			return fmt.Errorf("model %s: compose.files[%d] is empty", modelID, i)
		}
	}
	if strings.TrimSpace(c.Service) == "" {
		return fmt.Errorf("model %s: compose.service is required", modelID)
	}
	if strings.HasPrefix(strings.TrimSpace(c.Service), "-") {
		return fmt.Errorf("model %s: compose.service %q would reach docker compose as a flag", modelID, c.Service)
	}
	if mc.Cmd != "" {
		return fmt.Errorf("model %s: compose and cmd are mutually exclusive", modelID)
	}
	if mc.CmdStop != "" {
		return fmt.Errorf("model %s: compose and cmdStop are mutually exclusive, docker compose stops the service itself", modelID)
	}

	mc.CommandArgs = c.CommandArgs()
	mc.Cmd = strings.Join(mc.CommandArgs, " ")

	// The compose file interpolates these. A value the user set wins, so a
	// config can pin the port or take the project name into its own hands.
	if port > 0 && !envContainsKey(mc.Env, "LLAMA_SWAP_PORT") {
		mc.Env = append(mc.Env, fmt.Sprintf("LLAMA_SWAP_PORT=%d", port))
	}
	if !envContainsKey(mc.Env, "COMPOSE_PROJECT_NAME") {
		mc.Env = append(mc.Env, "COMPOSE_PROJECT_NAME="+composeProjectName(modelID))
	}

	// Windows has no SIGTERM to forward into compose, so stopping the service
	// has to be an explicit command there.
	if runtime.GOOS == "windows" {
		mc.CmdStop = strings.Join(c.StopArgs(), " ")
	}

	return nil
}
