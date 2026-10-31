# Engines that serve more than one model

Date: 2026-10-31
Status: awaiting approval

## Intent

An engine can answer for more than one model name on the same port. halogen
does today: its container runs the Flash model and, on the Ryzen AI NPU,
`d1-2B`, a one-pass decision model. Both come back from the engine's own
`GET /v1/models`, and a request picks one by its `model` field — `d1-2B` is
served on `POST /v1/systemone` only, never on chat or embeddings.

llama-swap cannot express this. Dispatch resolves the request's model through
`cfg.RealModelName` (`internal/config/config.go:313`); with no entry named
`d1-2B` the request dies at `internal/swaputil/http.go:185` with `404 no router
for requested model`, even though `POST /v1/systemone` is already a routed
endpoint (`internal/server/server.go:156`) and the upstream answers it. Measured
2026-10-31: `POST :8731/v1/systemone {"model":"d1-2B",...}` → 200; the same body
through `:8080` → 404.

The blocker is lifecycle, not proxying: llama-swap is one process per model id
(`internal/router/group.go:45` calls `process.New` per model), and both models
live in one container. A second ordinary model entry would start and stop that
container twice.

## Goals

- A model can list the further upstream models its engine also serves, and each
  is dispatchable by that name through llama-swap.
- Each appears in `GET /v1/models` with its own name, context length,
  capabilities and metadata — not the parent's.
- Nothing else changes: one process, one TTL, one swap group, one health check.
  A request to a served model loads the engine that serves it, and unloading it
  unloads the engine, exactly as the parent's own name does.
- The mechanism is engine-agnostic and defaults to absent, so engines that do
  not serve a second model (today: all of them but halogen) behave identically.

## Non-goals

- **Per-served-model lifecycle.** No own `cmd`, `proxy`, `compose`, `ttl`,
  `env`, `timeouts`. Those describe the process, and there is one process.
- **Per-served-model filters.** `filters`, `useModelName` are the parent's
  request-shaping, keyed on the id the client used; a served model gets none.
- **Capability discovery for a served model.** It is not a managed model, so
  nothing probes it; the config states its context and modalities or they stay
  unlisted.
- **Aliases for a served model.** An alias already resolves to a model id; a
  served model is not one. If someone wants a second name for `d1-2B`, that is a
  question for later.

## Anti-goals

- Two model entries pointing at one container, with the two lifecycles racing.
- Special-casing halogen (or `/v1/systemone`) anywhere in Go.
- Making an engine's extra models discoverable by probing `/v1/models`
  upstream. The probe would have to run before the engine is up or be
  re-invalidated on swap; the config already knows the answer.

## What was decided, and by whom

**The user decided these. Not open for redesign.**

1. **Shape: first-class second model.** `d1-2B` gets its own id in
   `GET /v1/models`, its own context (2048) and metadata, and dispatch by body
   model — while sharing halogen's process: loading it loads the container,
   unloading it unloads the container, `ttl` never evicts it alone.
2. **Spelling: a `serves:` block on the parent model**, not per-alias overrides.
   The concept is "this engine serves more than one model", which is a property
   of the engine, so future engines (strixite and the rest, which support no
   second model today) opt in by writing the same block.

The alternative rejected in conversation: router-level process sharing, where a
real second model entry declares the process it runs in. Most general, but
`matrix.go`, `group.go`, `capacity.go` and the scheduler all key on model id and
each would need to learn about siblings — a much larger change for no behaviour
a client can see.

## Config surface

```yaml
models:
  halogen:
    compose: {...}            # unchanged
    proxy: http://127.0.0.1:8731
    ttl: 0
    metadata: {...}           # the parent's own listing metadata
    capabilities: {...}       # the parent's own, as today
    serves:
      d1-2B:
        name: "d1-2B decisions"          # optional; /v1/models "name"
        description: "..."               # optional
        capabilities:                    # same keys as a model's block
          in: [text, image]
          out: [decisions]               # a /v1/systemone model
          context: 2048
        metadata:                        # lands in meta.llamaswap
          backend: npu
          task: sets
          endpoints: ["/v1/systemone"]
```

An empty or absent `serves:` block is today's behaviour, byte for byte.

## The mechanism

Children never enter `Config.Models`. They live in their own map, so no router
backend, group, matrix or capacity pass can ever build a process for one:

```go
// internal/config
type ServedModelConfig struct {
    Name         string          `yaml:"name"`
    Description  string          `yaml:"description"`
    Capabilities ModelCapConfig  `yaml:"capabilities"`
    Metadata     map[string]any  `yaml:"metadata"`
}

// Config gains: servedBy map[string]string  (child id -> parent id)
//               served    map[string]ServedModel (child id -> block + parent)
```

One branch makes everything else work:

```go
func (c *Config) RealModelName(search string) (string, bool) {
    if _, found := c.Models[search]; found { return search, true }
    if name, found := c.aliases[search]; found { return name, found }
    if parent, found := c.servedBy[search]; found { return parent, true }   // new
    return "", false
}
```

`RealModelName` is the single door dispatch (`internal/swaputil/http.go:251`),
`/api/models/load|unload` (`internal/server/apigroup.go:183`), filters
(`internal/server/filters.go:117`), selectors and the router all go through, so
a request for `d1-2B` acquires halogen's process, TTL, health check and swap
group for free. The request body keeps `"model": "d1-2B"` — nothing rewrites it
— so the engine still routes to the NPU model.

Two things must be said explicitly rather than inherited:

- **`resolveFilters` returns no rewrite for a served id.** The parent's
  `useModelName` and `filters` describe the parent's own upstream name and
  body; applying them to `d1-2B` would send the wrong model name (or strip the
  wrong fields) upstream. Served ids resolve to their own block and pass
  through untouched.
- **The listing renders the child's declared block.** `handleListModels`
  (`internal/server/api.go:212-228`) walks `s.cfg.Models` and merges discovered
  capabilities per id; a served model has no discovery key of its own, so the
  record is built from its declared `capabilities` (via `renderCapabilities`)
  and `metadata`, with `status` read from the parent's process state and
  `internalMetadata {"type": "model", "servedBy": "<parent>"}`.

## Where the code changes

- `internal/config/model_config.go` — `ServedModelConfig`, `ModelConfig.Serves`.
- `internal/config/load.go` — after compose/alias resolution: register each
  child, reject an empty id, the parent's own id, or a collision with a model
  id, an alias, a peer model, a selector, a profile pin or another child; a
  message naming both sides.
- `internal/config/config.go` — `servedBy`/`served` maps, the `RealModelName`
  branch, and an accessor for the listing path.
- `internal/server/api.go` — emit a record per served child; `/running` and
  `/api/performance` keep reporting the parent only.
- `internal/server/filters.go` — skip `useModelName`/`filters` for a served id.
- `docs/config.example.yaml`, `config-schema.json`, and the KB guide
  `docs/kb/guides/model-runtime/capabilities-and-model-listings.md` (its
  `config_keys` gain `models.*.serves`), per `AGENTS.md`.

Not touched: `internal/router/*`, `internal/process/*`, the UI, the scheduler.

## What the guide and the example must say

- The second model is served by the same process: one `ttl`, one unload, one
  health check. `POST /api/models/unload/d1-2B` stops halogen.
- A request to a served model starts the engine if it is not running.
- Its request/response shapes are the engine's own (`/v1/systemone` here); the
  listing does not make llama-swap translate anything.
- Its `context` in `capabilities` is the only context number clients see; it is
  never discovered.
- Activity metrics and the inflight view attribute its requests to the parent,
  because they key on the process.

## Testing

- `TestConfig_ServedModelResolvesToParent` — `RealModelName("d1-2B")` returns
  the parent, and `Models` does not gain a `d1-2B` entry.
- `TestConfig_ServedModelCollisions` — child id equal to parent/model/alias/
  peer/selector is an error naming both.
- `TestProxy_ServedModelIsListed` — `GET /v1/models` contains `d1-2B` with
  `context_length: 2048`, its declared modalities, its metadata, and status
  mirroring the parent.
- `TestProxy_ServedModelDispatchesToParent` — a `POST /v1/systemone` naming
  `d1-2B` reaches the parent's upstream with the body's model unchanged, and
  `/upstream/d1-2B/v1/systemone` does too.
- `TestProxy_ServedModelIgnoresParentUseModelName` — a parent with
  `useModelName` set leaves a served request's body alone.
- `make test-dev` for the package set.

## Left to the builder

- Whether the served block should also accept `unlisted`.
- Whether `serves:` on a peer should be an error now or a later feature.
- Whether `/v1/models` should carry the child's own `aliases`-like relation to
  the parent beyond `servedBy`.
- How the UI's model picker renders a `servedBy` record (no code change
  expected; the picker reads ids and statuses).

## My calls (made while writing this, not agreed with the user)

- Children live outside `Models`, so no router backend can build a second
  process. This is what makes the change small.
- The child's context is declared, never probed. Guessing from the engine's
  `/v1/models` would need a probe anyway.
- Metrics, inflight and the activity log attribute served-model traffic to the
  parent. It is the same process and the same load; splitting the counters
  would be a new bookkeeping layer for a listing feature.
- Collisions are load errors, not warnings: a silently shadowed alias would
  send requests to a model nobody asked for.
