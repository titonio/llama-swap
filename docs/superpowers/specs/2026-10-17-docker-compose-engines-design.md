# Docker Compose as a first-class engine type

Date: 2026-10-17
Status: approved 2026-10-17 — implementation plan:
`docs/superpowers/plans/2026-10-17-docker-compose-engines.md`

## Intent

Today a containerised engine is expressed as a `cmd:` string
(`docs/config.example.yaml:608`):

```yaml
"docker-llama":
  cmd: docker run --name ${MODEL_ID} ...
  cmdStop: docker stop ${MODEL_ID}
```

That works, but the user owns everything compose already solves: the port
mapping, the container lifecycle, the stop command. Two people with the same
`docker run` line get different results, and the port mapping is the classic
trap — llama-swap's proxy points at a port the container never published, and
the only symptom is a health check timeout.

The goal: a model can be described as *a service in a compose file*. llama-swap
owns starting it, pointing at it, health-checking it and stopping it. The
compose file stays a normal compose file.

## Goals

- A model whose engine comes from `docker compose` is configured with a
  `compose:` block instead of `cmd:`.
- llama-swap allocates the host port and hands it to the container; the user
  never hand-maps a port to a proxy.
- Nothing above the model changes: swapping, TTL/unload, health checking,
  routing, groups, matrix, the UI, and the log view all behave as they do now.
- Reload/`docker compose down`-style cleanup on unload leaves the container
  filesystem cache in place, so the next load is fast.

## Non-goals

- **Discovering the port from the compose file.** Reading `ports:` and asking
  `docker compose port` was considered and rejected: it has the most ways to be
  wrong (multiple ports, `network_mode: host`, `range`, no published port).
- **Compose file as the source of models.** Auto-generating one model per
  service needs a labelling convention and turns the compose file into a second
  config format.
- **A config key per compose flag.** `--env-file`, `--profile`, `-p`,
  `--wait-timeout` all already have standard `COMPOSE_*` environment variables.
  llama-swap exposes what has no environment equivalent, nothing more.
- **`docker compose down`.** Removing containers throws away the layer cache
  and forces a recreate. Unload stops; it does not remove.
- **A new `Process` implementation.** See "Why this is small" below.
- Any UI work beyond the `cmd` field already shown by `/api` and the log view
  (`internal/server/api.go:356`).

## Anti-goals

- Making the compose file llama-swap-specific beyond one environment variable.
- Breaking the existing `cmd: docker run ...` recipe, which stays valid.
- Requiring a compose version, flag, or plugin that a user on Docker Desktop or
  Docker CE might not have.

## What was decided, and by whom

**The user decided these three. They are not open for redesign.**

1. **Shape: one model points at one compose service.** Config carries the
   compose files and the service name; llama-swap owns the lifecycle.
2. **The endpoint: llama-swap exports the allocated host port.** llama-swap
   keeps allocating a free port as it does today, passes it to the compose run
   as `LLAMA_SWAP_PORT`, and the compose file interpolates it into its port
   mapping. The existing default proxy (`http://localhost:${PORT}`) keeps
   working. The user does not name the container port in llama-swap config.
3. **Compose file surface: a `files:` list, everything else via `COMPOSE_*`
   environment variables.** `files` becomes repeated `-f` flags. Profiles, env
   files and the project name are passed through the existing `env:` block.
   llama-swap adds only the two variables that have no compose equivalent of
   their own (below).

## Config surface

```yaml
models:
  vllm-qwen:
    compose:
      files:
        - ./compose/vllm.yml
        - ./compose/gpu.override.yml     # each entry is one -f
      service: vllm
    env:
      - "COMPOSE_PROFILES=cuda"          # passthrough, as before
      - "COMPOSE_ENV_FILES=.env.gpu"     # passthrough, as before
    # proxy: http://localhost:${PORT} is still the default
    # checkEndpoint: as before
```

```yaml
# ./compose/vllm.yml — a normal compose file
services:
  vllm:
    image: vllm/vllm-openai:latest
    command: ["--model", "Qwen/Qwen3-8B"]
    ports:
      - "${LLAMA_SWAP_PORT}:8000"        # the whole convention
```

Rules:

- `compose.files` — required, at least one entry. Paths are relative to
  llama-swap's working directory, exactly like `cmd` today. Compose then
  applies its own rule for the project directory (the directory of the first
  `-f` file), so `./models`, `env_file` and build contexts inside the compose
  file resolve the way compose documents.
- `compose.service` — required, non-empty.
- `compose` and `cmd`/`cmdStop` are mutually exclusive as the user writes them.
  Supplying both is a load-time config error.
- Many models may share the same `files`. Each gets its own project name, so
  they never collide with each other or with the user running `docker compose
  up` by hand on the same files.

## What llama-swap sets

Two environment variables, and only these:

- `LLAMA_SWAP_PORT=<allocated host port>` — always allocated for a model with a
  `compose` block, so it is always available for interpolation.
- `COMPOSE_PROJECT_NAME=llama-swap-<modelID>` — makes the stack private to
  llama-swap.

An entry the user writes in `env:` wins over either default. Both are appended
after macro resolution, so a `$` in a model ID is never re-scanned.

### Turning a model ID into a project name

Model IDs are free-form YAML keys — `Qwen/Qwen3-8B` and `meta.llama3:8b` are
both legal today — but compose rejects any project name outside
`[a-z0-9][a-z0-9_-]*`. So the ID is mapped, not copied:

- ID already valid: `llama-swap-<id>`. Readable, and `docker compose ps` output
  still matches the config.
- ID needs changing: `llama-swap-<sanitized>-<8 hex of sha256(id)>`, where
  sanitizing lowercases and replaces every other character with `-`. The hash of
  the **original** ID is what keeps the promise that distinct models never share
  a project name; lowercasing or replacing alone would collide (`Foo` / `foo`).

This is a pure function, so it gets a unit test rather than a debate. A user who
wants a specific project name sets `COMPOSE_PROJECT_NAME` in `env:` and wins.

Known limitation, stated in the guide: two llama-swap instances sharing one
config on one host will manage the same project name for the same model (and
should not be run that way).

### Stop, by platform

POSIX uses the measured SIGTERM path and nothing else.

Windows cannot: there is no SIGTERM, and `ModelConfig.UnmarshalYAML` sets a
platform default of `taskkill /f /t /pid ${PID}`
(`internal/config/model_config.go:212-214`), which force-kills the compose
client and would orphan the containers — precisely the outcome the measurement
below rules out on POSIX. `sendStopSignal` prefers `CmdStop` whenever it is
non-empty (`internal/process/process_command.go:658`), so for a compose model
that default must be cleared and replaced with the stack-stopping equivalent:

```
docker compose -f <files...> stop <service>
```

That stops the containers and the attached `up` then exits on its own. It is a
string, so it inherits the path-quoting behaviour every hand-written `cmdStop`
already has; paths without spaces are unaffected.

Consequence for the config rule: `compose` and `cmd`/`cmdStop` are mutually
exclusive **as written by the user**. A derived or platform-default value is
llama-swap's, not the user's, and validation must not trip over it.

## The mechanism

llama-swap runs compose **attached**, not detached:

```
docker compose -f ./compose/vllm.yml -f ./compose/gpu.override.yml up vllm
```

and the existing `ProcessCommand` lifecycle runs it unchanged.

### Why this is small

`internal/process/process_command.go` already does, for any child process:
port allocation, log capture into the log view, a health-check loop through the
reverse proxy, premature-exit detection, graceful stop then SIGKILL escalation,
state machine and TTL wiring. An attached `docker compose up` *is* such a child:
it lives exactly as long as the containers, streams their logs to its stdout,
and exits when they stop. Detached (`-d`) is what would force a new `Process`
implementation, a log follower, and `docker compose port` resolution — an
attached run deletes all three.

### Measured, not assumed

Verified on this machine, Docker 29.6.2 / Compose v5.3.1 (throwaway containers,
cleaned up):

- `LLAMA_SWAP_PORT=5813` reached the port mapping: `0.0.0.0:5813->8000/tcp`.
- Container logs stream to the child's stdout, including pull progress.
- SIGTERM to the process group makes compose stop the containers **gracefully**:
  the container's `TERM` trap ran and it exited `0`, with compose logging
  `Compose Stopping Gracefully ... Container Stopped`, in **0.2s**. The compose
  client exits `130`.
- Containers are left **`Exited`, not removed** — the desired cache-preserving
  unload.
- No container survived the stop: nothing was orphaned and nothing kept VRAM.

Why attached `up` needs no port discovery: llama-swap already knows the host
port, because it chose it.

Two facts that make this safe in the existing code:

- `process_command.go:542-546` already treats a non-zero exit while
  `StateStopping`/`StateShutdown` as expected, logging it at debug. Compose's
  `130` is therefore already handled, with no change.
- Loading progress still works: `parseLoadingProgress` parses the **health-check
  response body**, not stdout, so compose's `service-1 |` log prefixes cannot
  break it. No `--no-log-prefix`, and no version-sensitive flag, is needed.

### The one new seam

`SanitizeCommand` (`internal/config/commands.go:11`) splits `cmd` with shlex. A
synthesized command string containing a path with a space or a backslash would
be mangled, and Windows and POSIX need different quoting. Rather than write
quoting code, an unexported argv override is added:

```go
// in ModelConfig, alongside Cmd
CommandArgs []string `yaml:"-"`
```

```go
// internal/config/model_config.go:225
func (m *ModelConfig) SanitizedCommand() ([]string, error) {
    if len(m.CommandArgs) > 0 {
        return m.CommandArgs, nil
    }
    return SanitizeCommand(m.Cmd)
}
```

`yaml:"-"` keeps it out of the user-facing format and out of the JSON schema.

`Cmd` is still filled with the readable command, because three existing readers
must keep working:

- `internal/capcompat/service.go:86` builds a capability cache key from
  `mc.Cmd + mc.Proxy + mc.UseModelName`; two compose models sharing a proxy must
  not collide.
- `internal/server/api.go:356` returns `Cmd` to the UI — the user sees exactly
  what llama-swap ran.
- the start-command log line.

## Where the code changes

| File | Change |
|---|---|
| `config-schema.json` | add `compose` (`files` array of strings, `service` string) to `/properties/models/additionalProperties`; relax `required: ["cmd"]` to allow `compose` instead |
| `internal/config/model_config.go` | `Compose *ComposeConfig`, the `CommandArgs` field, `SanitizedCommand` override |
| `internal/config/compose.go` | new: compose → argv, `Cmd`, project name, env defaults, platform `cmdStop` |
| `internal/process/process_command.go` | three lines: the compose hint on a health-check timeout (the only diff in this package) |
| `internal/config/macros.go` | allocate a port for a model that has a `compose` block (today the condition is `${PORT}` in `cmd` or `proxy`); record the allocated port per model |
| `internal/config/load.go` | after decode and the existing validation: build `CommandArgs`, `Cmd`, and the two `env` defaults from the recorded port |
| `internal/config/config.go` | any new literal defaults |
| `docs/config.example.yaml` | a compose model example |
| `docs/kb/guides/model-runtime/docker-compose-engines.md` | new guide |
| `internal/config/*_test.go` | see Testing |

Ordering is load-bearing: validation and macro resolution must see the *user's*
config, so translation happens **after** decode and validation, and the port is
allocated during macro resolution and recorded for the translation step to
consume.

The macro guard at `internal/config/macros.go:176-183` must be relaxed with it.
Today, a `${PORT}` in `proxy` with no `${PORT}` in `cmd` is a **hard load
error**, and the default proxy (which llama-swap injects itself,
`internal/config/macros.go:128`) contains it — so every compose model fails to
load unless the guard learns about `compose`. A compose model always gets a
port, per the user's decision that llama-swap exports it; that holds even when
the user writes an explicit `proxy:` without `${PORT}`, in which case the port
is allocated and unused, and the compose file is free to interpolate
`${LLAMA_SWAP_PORT}` anyway.

`internal/process/` keeps its entire lifecycle untouched. The single exception
is the timeout hint in failure mode 1 (three lines, and `p.config` already
carries the `ModelConfig`, `internal/process/process_command.go:110`) — the
scope claim in this document is "no new process type, no lifecycle change", not
"no diff in that package".

## Failure modes the guide must cover

Per `docs/kb/README.md`, the guide has to say what goes wrong:

1. **The compose file does not use `${LLAMA_SWAP_PORT}`.** The proxy points at a
   port with nothing listening; the only symptom today is `health check timed
   out`. The plan is to append a compose-specific hint to that error when
   `config.Compose != nil` — the check is three lines in the existing path.
2. **A cold image.** `docker compose up` pulls before the container starts, and
   the health-check deadline is not extended by stdout progress. First load of a
   multi-GB image can time out: pre-pull, or raise `healthCheckTimeout`.
3. **llama-swap itself in a container.** `localhost` cannot reach a sibling
   stack. `host.docker.internal` (or a `proxy:` value of the user's choosing) is
   the answer — existing config, and it must be said out loud in the guide.
4. **`unloadTimeout`** (`DEFAULT_UNLOAD_TIMEOUT = 10`, `config.go:13`) must
   exceed the compose stop grace period plus the engine's own unload time. If
   compose hangs past the timeout llama-swap escalates to SIGKILL, which kills
   the compose client and can leave containers running — the one path where a
   container can outlive a model.
5. **`.env` and relative paths** resolve as compose defines them (project
   directory = directory of the first `-f` file), not relative to
   `llama-swap.yaml`.

## Testing

Following `AGENTS.md`: `TestProxy_`-style names, `make test-dev` after Go
changes, `make test-all` before commit.

- Parsing: `compose.files`/`compose.service` decode; missing `service` and empty
  `files` are errors; `compose` + `cmd` together is an error.
- Translation: the argv is exactly
  `["docker","compose","-f",file1,"-f",file2,"up",service]`; `Cmd` is set; the
  two env defaults are present; a user `env:` entry overrides
  `COMPOSE_PROJECT_NAME`.
- Ports: a compose model with no `${PORT}` anywhere still gets a port, and
  `LLAMA_SWAP_PORT` holds the same value the proxy uses.
- Project names: a conforming ID, a non-conforming ID, and two IDs that
  sanitize to the same string but must not collide.
- Windows: a compose model does not keep the platform-default `taskkill`
  `cmdStop`, and the derived one is present instead.
- Schema/example: the compose example in `docs/config.example.yaml` validates
  (`internal/config/config_schema_test.go`).
- KB: `TestKB_FrontmatterIsValid` passes with the new guide's `config_keys`.
- Optional and worthwhile: a fake `docker` earlier on `PATH` that records argv,
  driven through `process.New`, to prove the argv that reaches `docker compose`
  is the intended one.

## Left to the builder

- Exact `ComposeConfig` field names and YAML tags, and whether `Compose` is
  retained on `ModelConfig` after translation (keeping it is required for
  failure mode 1's hint and recommended for the API).
- The precise wording of the timeout hint.
- The new guide's tag list and whether `writing-cmd.md` gets a one-line pointer
  to it (its `tags` already include `docker` and `container`).
- Whether `compose.files` accepts one file or a list in the example.
- Changelog wording.

## My calls (made while writing this, not agreed with the user)

- Attached `up` instead of the `-d --wait` + `port` + `down` sequence sketched
  during the conversation. Same user-visible contract, far less machinery, and
  measured as a graceful stop. Containers are stopped and left in place rather
  than removed.
- No compose flags at all in the synthesized command: `--no-log-prefix` turns
  out to be unnecessary, so the feature does not depend on a compose version.
- The argv override (`CommandArgs`) instead of quoting rules for paths.
- `cmd` stays populated for the cache key, the API and the log line.
- **Windows is in scope.** It costs a derived `cmdStop` (see "Stop, by
  platform"), because the alternative is a platform where compose models are
  silently force-killed and leave containers running. If Windows support is not
  wanted in this change, dropping it removes the derived `cmdStop` and shrinks
  the diff — that is the one call here worth overruling.
- Project names are derived with a hash for non-conforming IDs, rather than
  asking users to keep model IDs compose-safe.
- The `${PORT}` guard is relaxed for compose models rather than making the user
  write `${PORT}` into a `cmd` they do not have.
- The unknown-flag risk was avoided rather than documented: no compose flag is
  passed, so no minimum compose version is imposed.
