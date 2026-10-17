# Docker Compose Engines Implementation Plan

> **For the implementing agent:** REQUIRED SUB-SKILL: use superpowers:executing-plans (or
> superpowers:subagent-driven-development) to implement this plan task-by-task. Steps use
> checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let a llama-swap model declare that its inference engine runs as a service in a docker
compose project (`compose:` block) instead of as a command llama-swap execs itself, with the same
start/stop/health/log lifecycle as today.

**Architecture:** No new `Process` type. A `compose:` model is translated once, at config load, into
the fields the existing lifecycle already understands: `CommandArgs` = `docker compose -f …
up <service>` run **attached** (no `-d`), an allocated `${PORT}` exported to the child as
`LLAMA_SWAP_PORT`, and `COMPOSE_PROJECT_NAME` pinned per model. `internal/process` is untouched
except for one compose-specific hint on the health-check timeout message. Full design and the
measured evidence behind it: `docs/superpowers/specs/2026-10-17-docker-compose-engines-design.md`.

**Tech Stack:** Go (stdlib `os/exec` via existing `internal/process`), `gopkg.in/yaml.v3`,
`github.com/google/jsonschema-go` for schema tests, `docker compose` v2+ as a runtime dependency of
the user (not of the build).

**Architecture review — verify all of these before changing `Cmd`.** The translate-at-load approach
means `ModelConfig.Cmd` is now a display/cache-key string for compose models, and
`ModelConfig.CommandArgs` is what actually execs.
1. `grep -rn '\.Cmd\b' --include=*.go internal/` — confirm nothing infers "starts a process" from a
   non-empty `Cmd`, and every command-line UI uses `SanitizedCommand()`.
2. `grep -rn 'url.Parse(.*Proxy\|Proxy)' --include=*.go internal/routers/` — all proxy URL parse
   sites must agree, so `${PORT}` must be substituted into `proxy` in the macro phase even when
   `cmd` has no `${PORT}` (Task 2).
3. `grep -rn 'CmdStop' --include=*.go internal/` — the Windows default must not be applied to
   compose models, or `cmdStop` stops the SIGTERM shutdown path compose relies on.

## Global Constraints

- **TDD.** Write the failing test, run it, watch it fail for the stated reason, then implement. No
  implementation code before a failing test.
- **Commit after every task** (message given per task). Test output must be pasted, not claimed.
- **`go test -race ./...`** before each commit. Repo rule: run each non-`pkg/` package with its own
  `-count=1` — cached results hide flakes.
- **No new Go dependencies.** `docker` and `docker compose` are only ever invoked as child
  processes; never imported.
- **Portable code:** must build and pass on Linux, macOS and Windows (CI runs all three).
- **`cmd` and `compose` are mutually exclusive**, and a compose model may not set `cmdStop` — compose
  owns shutdown. Validation errors must name the model and the field.
- **The child process stays attached** (`docker compose up <service>`, never `-d`). Detached mode
  would break premature-exit detection and log capture.
- **Containers are stopped, never removed.** No `docker compose down`, no `-v`, no `--rm` anywhere;
  `stop` preserves a bind-mounted model cache.
- Docs: a new config option requires a KB guide page (AGENTS.md) and an example in
  `docs/config.example.yaml` (validated against `config-schema.json` by a test).
- Match existing naming and style; no abstractions beyond the two small types below.

---

### Task 1: Config surface for `compose:`

**Files:**
- Create: `internal/config/compose.go`
- Modify: `internal/config/model_config.go` (struct fields ~`:20-100`, `UnmarshalYAML` Windows
  default ~`:180-215`, `SanitizedCommand()` `:225-227`)
- Test: `internal/config/compose_test.go` (create), `internal/config/model_config_test.go`,
  `internal/config/config_windows_test.go`

**Interfaces:**
```go
// ComposeConfig describes an inference engine that runs as a service in a docker compose project.
type ComposeConfig struct {
	Files   []string `yaml:"files"`   // compose files, in -f order; relative to the llama-swap config dir
	Service string   `yaml:"service"` // the service that runs the inference engine
}

func (c *ComposeConfig) baseArgs() []string     // ["docker","compose","-f",f1,...,"-f",fN]
func (c *ComposeConfig) CommandArgs() []string  // baseArgs + ["up", c.Service]
func (c *ComposeConfig) StopArgs() []string     // baseArgs + ["stop", c.Service]

// ModelConfig gains:
Compose      *ComposeConfig `yaml:"compose"`
CommandArgs  []string       `yaml:"-"`
```

- [ ] **Step 1: Write the failing tests.** In `internal/config/compose_test.go`: `CommandArgs()`
      puts every file after its own `-f`, in order, then `up` and the service; `StopArgs()` the same
      with `stop`. Table-test the argv, e.g.
      `Files: {"a.yaml","b.yaml"}, Service: "vllm"` →
      `[]string{"docker","compose","-f","a.yaml","-f","b.yaml","up","vllm"}`.
      In `model_config_test.go`: a model YAML with a `compose:` block decodes into `Compose.Files` /
      `Compose.Service`; `SanitizedCommand()` returns `strings.Join(CommandArgs," ")` when
      `CommandArgs` is set, and `SanitizeCommand(Cmd)` when it is not.
- [ ] **Step 2: Run the tests, confirm the failures** (`undefined: ComposeConfig`, wrong argv).
- [ ] **Step 3: Implement.** Add the type and methods in `compose.go`; add the two `ModelConfig`
      fields. In `SanitizedCommand()`:
      ```go
      if len(m.CommandArgs) > 0 {
          return strings.Join(m.CommandArgs, " ")
      }
      return SanitizeCommand(m.Cmd)
      ```
      In `UnmarshalYAML`, only apply the Windows default when the model is not compose:
      ```go
      if runtime.GOOS == "windows" && defaults.Compose == nil {
          defaults.CmdStop = "taskkill /f /t /pid ${PID}"
      }
      ```
- [ ] **Step 4: Windows test.** In `config_windows_test.go`, assert a compose model has an empty
      `CmdStop` after load while a `cmd:` model still gets the taskkill default.
- [ ] **Step 5: Run** `go test -race -count=1 ./internal/config/` and the Windows test with
      `GOOS=windows go vet ./...` (compile check; the test itself only runs on Windows CI).
- [ ] **Step 6: Commit** — `config: add compose block surface to ModelConfig`

---

### Task 2: allocate a port for compose models

**Files:**
- Modify: `internal/config/macros.go` (the per-model loop that substitutes `${PORT}`; the port
  allocation condition and its guard, and `configMacroConfig`)
- Test: `internal/config/config_test.go` (subtest under `TestConfig_AutomaticPortAssignments`)

(`internal/config/load.go` consumes `configMacroConfig.Ports` in Task 3, not here.)

**Interfaces:**
```go
type configMacroConfig struct {
	Macros map[string]string
	Models map[string]map[string]string
	Ports  map[string]int // model ID → the port allocated to it; absent when none was allocated
}
```

- [ ] **Step 1: Write the failing test** in `TestConfig_AutomaticPortAssignments`:
      ```yaml
      startPort: 5800
      models:
        model1:
          compose: {files: [dc.yaml], service: vllm}
      ```
      assert `cmd`-less compose model still gets a port: `config.Models["model1"].Proxy ==
      "http://localhost:5800"`, and a second compose model gets `5801`. Keep the existing subtest
      `"Proxy value required if no ${PORT} in cmd"` passing **unchanged** — non-compose models must
      still be rejected with `model model1: proxy uses ${PORT} but cmd does not - ${PORT} is only
      available when used in cmd`.
- [ ] **Step 2: Run it, confirm the guard rejects the compose model.**
- [ ] **Step 3: Implement.** In the model loop, treat a `compose:` block as a port consumer: add
      `hasCompose := model["compose"] != nil` and extend the allocation condition to
      `cmdHasPort || proxyHasPort || hasCompose`; skip the `proxy uses ${PORT} but cmd does not`
      error when `hasCompose`; record `ports[modelID] = nextPort` at the same point `nextPort++`
      happens; initialise `ports := map[string]int{}` beside `nextPort` and set
      `declarations.Ports = ports` before `resolveConfigMacros` returns.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/config/`.
- [ ] **Step 5: Commit** — `config: allocate a ${PORT} for compose models`

---

### Task 3: translate a compose model into the command lifecycle

**Files:**
- Modify: `internal/config/compose.go` (append the translation + project-name helpers)
- Modify: `internal/config/load.go` (per-model loop, immediately before the
  `config.Models[modelId] = modelConfig` assignment)
- Test: `internal/config/compose_test.go`, `internal/config/config_test.go`

**Interfaces:**
```go
func composeProjectName(modelID string) string
func applyComposeModel(modelID string, mc *ModelConfig, port int) error
func envContainsKey(env []string, key string) bool
```

`composeProjectName` rule (write it exactly, it is the collision guard):

- `llama-swap-<modelID>` when the model ID matches `^[a-z0-9][a-z0-9_-]*$` and the result is ≤ 63
  chars.
- otherwise: lowercase the ID, replace every `[^a-z0-9_-]` run with `-`, prefix `llama-swap-`, trim
  leading/trailing `-`/`_`, fall back to `model` if empty, then append `-` plus the first 8 hex
  chars of `sha256(modelID)`, truncating the base so the whole name is ≤ 63 chars.

`applyComposeModel` order of operations: validate → set `CommandArgs`/`Cmd` → env defaults → Windows
`CmdStop`.

- [ ] **Step 1: Write the failing tests.** In `compose_test.go` table-test `composeProjectName`:
      `vllm` → `llama-swap-vllm`; `qwen`/`qwen` stay distinct; `Qwen/Qwen3-8B` →
      `llama-swap-qwen-qwen3-8b-<8 hex>`; a 80-char ID stays ≤ 63 and differs from another long ID
      sharing its first 60 chars. In `config_test.go` add `TestConfig_ComposeModel`:
      ```yaml
      startPort: 5800
      models:
        vllm:
          compose:
            files: [dc-compose.yaml, dc-compose.gpu.yaml]
            service: vllm
      ```
      assert all of: `Cmd == "docker compose -f dc-compose.yaml -f dc-compose.gpu.yaml up vllm"`,
      `CommandArgs` equals that argv, `Proxy == "http://localhost:5800"`,
      `env` contains `LLAMA_SWAP_PORT=5800` and `COMPOSE_PROJECT_NAME=llama-swap-vllm`.
      More subtests: (a) a user `env:` entry for `LLAMA_SWAP_PORT` / `COMPOSE_PROJECT_NAME` wins and
      is not duplicated; (b) `proxy: "http://localhost:9999"` (no `${PORT}`) still exports
      `LLAMA_SWAP_PORT`; (c) `models.x.cmd` + `compose` → error naming `x`; (d)
      `cmdStop` + `compose` → error naming `x`; (e) `compose: {service: vllm}` without files →
      error; (f) `compose: {files: [dc.yaml]}` without service → error; (g) blank file entry →
      error. Use `assert.ErrorContains` so the messages can be refined.
- [ ] **Step 2: Run them, confirm they fail** (`LLAMA_SWAP_PORT` missing, no validation).
- [ ] **Step 3: Implement** `applyComposeModel` and `envContainsKey` in `compose.go`
      (`strings.Cut(e, "=")` for the key). Errors:
      `model %s: compose.files is required`, `model %s: compose.files[%d] is empty`,
      `model %s: compose.service is required`, `model %s: compose and cmd are mutually exclusive`,
      `model %s: compose and cmdStop are mutually exclusive`.
- [ ] **Step 4: Wire it in `load.go`** in the per-model loop, before the assign:
      ```go
      if modelConfig.Compose != nil {
          if err := applyComposeModel(modelId, &modelConfig, macroConfig.Ports[modelId]); err != nil {
              return Config{}, err
          }
      }
      ```
      `macroConfig` is already in scope from `resolveConfigMacros`.
- [ ] **Step 5: Run** `go test -race -count=1 ./internal/config/` and `./internal/process/` (nothing
      there may break).
- [ ] **Step 6: Commit** — `config: start compose engines as attached docker compose processes`

---

### Task 4: schema + example config

**Files:**
- Modify: `config-schema.json` (the `properties.models.additionalProperties` object — it currently
  has `"required": ["cmd"]` and a `cmd` property)
- Modify: `docs/config.example.yaml`
- Create: `docs/example-compose.yaml`
- Test: `internal/config/config_schema_test.go` (`TestConfig_ExampleMatchesSchema`) — existing test,
  must keep passing

**Interfaces:** none (declarative).

- [ ] **Step 1: Write the failing test.** Nothing new to author: add the example to
      `docs/config.example.yaml` first and watch `TestConfig_ExampleMatchesSchema` fail, which is the
      red step. Add a live model directly after the existing `"docker-llama"` model
      (`docs/config.example.yaml:608-625`, which is the `docker run` + `cmdStop: docker stop` analogue)
      and a small checked-in compose file beside the config, so the example is self-consistent:
      ```yaml
        "docker-llama-compose":
          compose:
            files: [docs/example-compose.yaml]
            service: llama
          proxy: "http://127.0.0.1:${PORT}"
      ```
      `docs/example-compose.yaml`:
      ```yaml
      services:
        llama:
          image: ghcr.io/ggml-org/llama.cpp:server
          ports:
            - "${LLAMA_SWAP_PORT}:8080"
          volumes:
            - /mnt/nvme/models:/models
          command: ["--model", "/models/Qwen2.5-Coder-0.5B-Instruct-Q4_K_M.gguf"]
      ```
      (Live, not commented: the example file's other models are live too, e.g. `docker-llama`
      references `/mnt/nvme/models`.) Paths in `files:` are passed to the `docker compose` argv
      **verbatim**, exactly like `cmd` — so they are relative to llama-swap's working directory, not
      to the config file. The guide must say so and recommend absolute paths.
- [ ] **Step 2: Confirm the failure**, then edit the schema:
      - replace `"required": ["cmd"]` with
        `"anyOf": [{"required": ["cmd"]}, {"required": ["compose"]}]`
      - add a `compose` property: `type: object`, `additionalProperties: false`,
        `required: ["files","service"]`, `files` = array of non-empty strings (`minItems: 1`),
        `service` = string with `minLength: 1`, plus a description explaining that the engine runs as
        a compose service, that the service is run attached, and that `${LLAMA_SWAP_PORT}` is
        exported for the file's `ports:` mapping.
      - read the existing `cmd`/`cmdStop` property wording and match its style.
- [ ] **Step 3:** `go test -race -count=1 ./internal/config/ -run TestConfig_ExampleMatchesSchema`.
- [ ] **Step 4:** If the docs agent builds reference docs from the schema, run its tests too:
      `go test -race -count=1 ./internal/docagent/`.
- [ ] **Step 5: Commit** — `schema: document the compose model block`

---

### Task 5: compose-specific health-check timeout hint

**Files:**
- Modify: `internal/process/process_command.go` (the health-check timeout error, inside `run()` /
  `doStart()`)
- Test: `internal/process/loading_progress_test.go` (new test beside
  `TestProcessCommand_LoadingProgressStalls`)

Why: with a compose model the most likely cause of an unreachable engine is a `ports:` mapping that
does not publish `LLAMA_SWAP_PORT`, and that is invisible from llama-swap's side. One sentence in the
error is the whole support story.

- [ ] **Step 1: Write the failing test.** Mirror `TestProcessCommand_LoadingProgressStalls`: a model
      with `Compose: &config.ComposeConfig{Files: []string{"dc.yaml"}, Service: "vllm"}` whose proxy
      never answers; `EnsureReady` error must end with
      `but the model is a docker compose service - check that its ports: mapping publishes
      LLAMA_SWAP_PORT`. The existing non-compose subtests assert `HasSuffix` on
      `health check timed out after 1.5s` and must keep passing — the hint may only be appended when
      `p.config.Compose != nil`.
- [ ] **Step 2: Implement** by appending to the composed error message when `p.config.Compose != nil`.
- [ ] **Step 3:** `go test -race -count=1 ./internal/process/`.
- [ ] **Step 4: Commit** — `process: explain compose port publishing on health check timeout`

---

### Task 6: documentation

**Files:**
- Create: `docs/kb/guides/model-runtime/docker-compose-engines.md`
- Modify: `docs/kb/README.md` (index table row — frontmatter `title`, `summary`, `category` MUST
  match the index exactly; `TestKB_FrontmatterIsValid` enforces it)
- Modify: `docs/config.example.yaml` only if Task 4 left a gap

Guide must contain, per AGENTS.md "good docs say what goes wrong":
- a minimal complete example: `compose:` block + the compose file with
  `ports: ["${LLAMA_SWAP_PORT}:8000"]`, `command:`/`environment:` for the engine, and a
  `healthcheck:` (optional; llama-swap uses `checkEndpoint`);
- why the port is `LLAMA_SWAP_PORT` and not `${PORT}:8000` (compose's own interpolation rejects a
  zero-length variable, so `${PORT}:8000` fails at start);
- `unloadTimeout` guidance: the SIGTERM chain is llama-swap → `docker compose up` → container
  `stop_grace_period`; if the engine needs more than the default to shut down, raise
  `unloadTimeout` (and keep compose's `stop_grace_period` shorter than it);
- `COMPOSE_PROJECT_NAME` per model: why two models sharing one compose file do not collide, and how
  to override it;
- containers are **stopped, not removed** — model caches on bind mounts survive restarts;
- `service` **and** `files` are both required (at least one entry each — see Task 3 validation);
  entries are passed verbatim, so use absolute paths when llama-swap is not started from the
  directory holding the compose file;
- troubleshooting: "health check timed out" → port publishing; `docker compose -p llama-swap-<model>
  logs <service>` to see the container's view; the project's containers with `docker compose -p
  llama-swap-<model> ps`.
- `config_keys` frontmatter: `models.*.compose`, `models.*.compose.files`, `models.*.compose.service`.
- link the guide's full example to `docs/example-compose.yaml` (created in Task 4) rather than
  inlining a second copy that will drift.
- [ ] **Step 1:** write the guide; **Step 2:** add the index row in `docs/kb/README.md`;
      **Step 3:** `go test -race -count=1 ./internal/docagent/ -run TestKB`
      (`TestKB_FrontmatterIsValid` is at `internal/docagent/golden_test.go:29`, and
      `TestKB_CrossReferencesResolve` at `:130` catches a link to a missing file, so run both);
      **Step 4: Commit** — `docs: docker compose engines guide`

---

## Self-Review

Checked against the design's hard parts:

- **Port discovery** — designed away: the port is chosen by llama-swap, so there is nothing to read
  back from docker (no `docker compose port`, no `{{index .Publishers}}` FQDN trap). Task 2 + 3 only
  need to hand the same number to the child env and to the default proxy.
- **Liveness** — premature-exit detection is correct exactly because the child is attached: when a
  container dies, `docker compose up` exits and `prematureExit()` fires with the trailing log lines.
  No inspect polling, so nothing to get wrong.
- **Graceful stop** — SIGTERM reaches compose because `setProcAttributes` groups the child and
  `sendStopSignal` signals the group; compose forwards into container stop. Windows has no signals,
  so Task 3 derives `docker compose … stop <service>` as `cmdStop`; that is the only
  platform-specific behaviour and it is one line plus a test.
- **Shared compose file between models** — `COMPOSE_PROJECT_NAME` is always set (Task 3), so two
  models cannot tear down each other's containers.
- **Port starvation** — unchanged from today: TTL models keep their slot while idle.
- **Blast radius** — the only `internal/process` change is a conditional string; the model cache
  key (`ModelList`) must be re-checked by the implementer after Task 3 to confirm it either changes
  with a compose edit or does not need to (it hashes the config's command text).
- **Naming** — `ComposeConfig`, `CommandArgs`, `applyComposeModel`, `composeProjectName`,
  `envContainsKey` follow the existing `config` package style.

## Execution Handoff

Two ways to run this:

1. **Subagent-driven** — one fresh subagent per task, review between tasks.
2. **Inline** — this session, batched with checkpoints (this session has the design context loaded;
   Tasks 1–3 are tightly coupled).

Default recommendation: **inline for Tasks 1–3** (they share `compose.go` and the same failing tests,
so hand-offs cost more than they save), then subagent-driven for Tasks 4–6 (declarative).
