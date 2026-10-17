package config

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
