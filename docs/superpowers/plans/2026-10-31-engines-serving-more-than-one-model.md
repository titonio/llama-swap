# Engines That Serve More Than One Model Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let a model declare the further upstream model names its engine also answers for, so each is listed in `GET /v1/models` and dispatches to that one shared process.

**Architecture:** A `serves:` map on the parent `ModelConfig` registers child ids into two `Config` maps kept separate from `Models`. `RealModelName` grows one branch that resolves a child to its parent, which is the single door dispatch, load/unload APIs, selectors and the router already use. The listing emits one record per child from its declared capabilities plus the parent's process status. No router, process, or UI code changes.

**Tech Stack:** Go 1.x, `gopkg.in/yaml.v3`, standard `testing`/`net/http/httptest`, repo `Makefile` targets.

**Spec:** `docs/superpowers/specs/2026-10-31-engines-serving-more-than-one-model-design.md`

## Global Constraints

- Children never enter `Config.Models`; no router backend may build a process for a served id.
- The request body is never rewritten for a served id: no `useModelName`, no `filters`.
- An absent or empty `serves:` block must behave exactly as today.
- One process: the child has no `cmd`, `proxy`, `compose`, `ttl`, `env`, `timeouts`, `filters`, `aliases`.
- Config option added ⇒ KB guide under `docs/kb/guides/` must document it (`AGENTS.md`), plus `config-schema.json` and `docs/config.example.yaml`.
- `gofmt` before every commit; commit format `config: <what>` / `server: <what>` with an 80-column wrapped body.
- Verify with `go test -v -run '<new tests>' ./internal/...` then `make test-dev`, and `make test-all` before the final commit.

## Review Focus

1. **Peer FQN collision.** A served id equal to a peer model's fully qualified name (`peer/model`) would be claimed by `RealModelName` before peer routing and silently send a peer request to the local engine. Expect: config load error naming both.
2. **Parent request-shaping.** With `useModelName` or `filters` on the parent, a request naming a served id must reach the engine byte-identical, because those describe the parent's own upstream name and body.
3. **Unlisted parent.** `unlisted: true` hides a model from the listing only; a request naming the served id of an unlisted parent must still dispatch.
4. **Unload by served id.** `POST /api/models/unload/d1-2B` stops the parent's process, which is deliberate and must be documented, not discovered.
5. **Degenerate ids.** A served id that is empty, or equal to its parent's id, or equal to another served id, must be a load error, not a silent shadow.

---

### Task 1: Config surface and resolution

**Files:**
- Modify: `internal/config/model_config.go` (after `ModelConfig`, near line 198)
- Modify: `internal/config/config.go:230` (next to `aliases map[string]string`) and `internal/config/config.go:313-321` (`RealModelName`)
- Modify: `internal/config/load.go:209` (immediately after the `config.Models[modelId] = modelConfig` loop closes, before `validateSelectors`)
- Test: `internal/config/served_test.go` (create)

**Interfaces:**
- Produces: `config.ServedModel{ID, Parent, Name, Description string; Capabilities ModelCapConfig; Metadata map[string]any}`; `ModelConfig.Serves map[string]ServedModel` (yaml key `serves`); `(*Config).ServedModel(id string) (ServedModel, bool)`; `(*Config).ServedModels(parentID string) []ServedModel` (sorted by id); `RealModelName` resolving a child to its parent.

- [ ] **Step 1: Write the failing tests**

Create `internal/config/served_test.go`:

```go
package config

import "testing"

func loadServedConfig(t *testing.T, yaml string) (Config, error) {
	t.Helper()
	return LoadConfigFromReader(strings.NewReader(yaml))
}

func TestConfig_ServedModelResolvesToParent(t *testing.T) {
	cfg, err := loadServedConfig(t, `
models:
  halogen:
    proxy: http://127.0.0.1:8731
    serves:
      d1-2B:
        name: "d1-2B decisions"
        capabilities:
          in: [text, image]
          out: [decisions]
          context: 2048
        metadata:
          backend: npu
      `)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if parent, found := cfg.RealModelName("d1-2B"); !found || parent != "halogen" {
		t.Fatalf("RealModelName(d1-2B) = %q, %v want halogen, true", parent, found)
	}
	if _, exists := cfg.Models["d1-2B"]; exists {
		t.Error("served model must not become a managed model")
	}
	child, found := cfg.ServedModel("d1-2B")
	if !found || child.Parent != "halogen" || child.Capabilities.Context != 2048 {
		t.Fatalf("ServedModel = %+v, %v", child, found)
	}
	if len(cfg.ServedModels("halogen")) != 1 {
		t.Errorf("ServedModels = %+v", cfg.ServedModels("halogen"))
	}
}

func TestConfig_ServedModelCollisions(t *testing.T) {
	cases := map[string]string{
		"empty id": `
models:
  halogen:
    proxy: http://127.0.0.1:8731
    serves:
      "": {}
`,
		"parent id": `
models:
  halogen:
    proxy: http://127.0.0.1:8731
    serves:
      halogen: {}
`,
		"model id": `
models:
  halogen:
    proxy: http://127.0.0.1:8731
    serves:
      other: {}
  other:
    proxy: http://127.0.0.1:8732
`,
		"alias": `
models:
  halogen:
    proxy: http://127.0.0.1:8731
    aliases: [flash]
    serves:
      flash: {}
`,
		"peer fqn": `
peers:
  hub:
    proxy: http://127.0.0.1:9999
    models: [d1-2B]
models:
  halogen:
    proxy: http://127.0.0.1:8731
    serves:
      hub/d1-2B: {}
`,
	}
	for name, yaml := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := loadServedConfig(t, yaml); err == nil {
				t.Fatal("expected a load error")
			}
		})
	}
}
```

Add `"strings"` to the import block.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -v -run 'TestConfig_ServedModel' ./internal/config/`
Expected: FAIL — `cfg.RealModelName undefined` (compile failure is the red).

- [ ] **Step 3: Add the type and the maps**

In `internal/config/model_config.go`, after `ModelConfig`:

```go
// ServedModel is a further model name the engine behind this model also
// answers for. It shares the parent's process: one cmd, one proxy, one ttl.
type ServedModel struct {
	ID           string         `yaml:"-"`
	Parent       string         `yaml:"-"`
	Name         string         `yaml:"name"`
	Description  string         `yaml:"description"`
	Capabilities ModelCapConfig `yaml:"capabilities"`
	Metadata     map[string]any `yaml:"metadata"`
}
```

Add to `ModelConfig` (after `Capabilities ModelCapConfig`):

```go
	// Serves lists further upstream model names this model's engine also
	// answers for. Keyed by the name the client sends in the body.
	Serves map[string]ServedModel `yaml:"serves"`
```

In `internal/config/config.go`, next to `aliases map[string]string`:

```go
	// served models by id, and each parent's children
	served   map[string]ServedModel
	servedBy map[string]string
```

In `RealModelName`, after the alias lookup:

```go
	if parent, found := c.servedBy[search]; found {
		return parent, true
	}
```

Add the accessors next to `FindConfig`:

```go
// ServedModel returns the served model registered under id.
func (c *Config) ServedModel(id string) (ServedModel, bool) {
	m, found := c.served[id]
	return m, found
}

// ServedModels returns the models served by parentID, sorted by id.
func (c *Config) ServedModels(parentID string) []ServedModel {
	out := make([]ServedModel, 0, 1)
	for _, m := range c.served {
		if m.Parent == parentID {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
```

- [ ] **Step 4: Register children at load time**

In `internal/config/load.go`, add the call right after the `for _, modelId := range modelIds` loop that assigns `config.Models[modelId] = modelConfig` (line 209):

```go
	if err := registerServedModels(&config); err != nil {
		return Config{}, err
	}
```

and the function below it. `validateSelectors` and `validateProfiles` run later in `LoadConfigFromReader`, so `c.Selectors` is populated by decoding and safe to read here; `c.aliases` is populated at `internal/config/load.go:126` and the `setParamsByID` pass, so it already holds every routing name:

```go
// registerServedModels indexes each model's serves block by served id and
// rejects ids that another routing name would shadow.
func registerServedModels(c *Config) error {
	c.served = make(map[string]ServedModel)
	c.servedBy = make(map[string]string)
	for parentID, mc := range c.Models {
		for id, child := range mc.Serves {
			switch {
			case strings.TrimSpace(id) == "":
				return fmt.Errorf("model %s: serves has an empty model id", parentID)
			case id == parentID:
				return fmt.Errorf("model %s: serves id cannot be the model's own id", parentID)
			}
			if _, found := c.Models[id]; found {
				return fmt.Errorf("model %s: serves id %s conflicts with model %s", parentID, id, id)
			}
			if aliasOf := c.aliases[id]; aliasOf != "" {
				return fmt.Errorf("model %s: serves id %s conflicts with alias of model %s", parentID, id, aliasOf)
			}
			if _, _, found := c.ResolvePeerModel(id); found {
				return fmt.Errorf("model %s: serves id %s conflicts with a peer model", parentID, id)
			}
			if _, found := c.Selectors[id]; found {
				return fmt.Errorf("model %s: serves id %s conflicts with a selector", parentID, id)
			}
			if existing, found := c.servedBy[id]; found {
				return fmt.Errorf("model %s: serves id %s already served by model %s", parentID, id, existing)
			}
			if err := child.Capabilities.Validate(); err != nil {
				return fmt.Errorf("model %s serves %s: %w", parentID, id, err)
			}
			child.ID = id
			child.Parent = parentID
			c.served[id] = child
			c.servedBy[id] = parentID
		}
	}
	return nil
}
```

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test -v -run 'TestConfig_ServedModel' ./internal/config/`
Expected: PASS, five collision subtests and the resolution test green.

- [ ] **Step 6: Commit**

```bash
gofmt -w internal/config/*.go
git add internal/config/model_config.go internal/config/config.go internal/config/load.go internal/config/served_test.go
git commit -m "config: add model serves blocks for engines with more than one model"
```

---

### Task 2: Listing served models in `/v1/models`

**Files:**
- Modify: `internal/server/api.go:212-228` (inside the `for id, mc := range s.cfg.Models` loop, after the alias loop)
- Test: `internal/server/served_test.go` (create)

**Interfaces:**
- Consumes: `(*config.Config).ServedModels(parentID) []config.ServedModel`, `config.ServedModel.Parent`, `.ID`, `.Name`, `.Description`, `.Capabilities`, `.Metadata` from Task 1.
- Produces: one `modelRecord` per served id with `meta.llamaswap.servedBy` = parent id and `status` copied from the parent.

- [ ] **Step 1: Write the failing test**

Create `internal/server/served_test.go`:

```go
package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mostlygeek/llama-swap/internal/config"
	"github.com/mostlygeek/llama-swap/internal/process"
)

func TestProxy_ServedModelIsListed(t *testing.T) {
	cfg, err := config.LoadConfigFromReader(strings.NewReader(`
models:
  halogen:
    proxy: http://127.0.0.1:8731
    serves:
      d1-2B:
        name: "d1-2B decisions"
        capabilities:
          in: [text, image]
          out: [decisions]
          context: 2048
        metadata:
          backend: npu
`))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	local := newStubRouter([]string{"halogen"}, "ok")
	local.running = map[string]process.ProcessState{"halogen": process.StateReady}
	s := newTestServerWithConfig(cfg, local, newStubRouter(nil, ""))

	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}

	var resp struct {
		Data []modelRecord `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var child *modelRecord
	for i := range resp.Data {
		if resp.Data[i].ID == "d1-2B" {
			child = &resp.Data[i]
		}
	}
	if child == nil {
		t.Fatalf("d1-2B missing from listing: %+v", resp.Data)
	}
	if child.ContextLength != 2048 {
		t.Errorf("context_length = %d want 2048", child.ContextLength)
	}
	if child.Status["value"] != "loaded" {
		t.Errorf("status = %v want the parent's loaded state", child.Status)
	}
	md, _ := child.Meta["llamaswap"].(map[string]any)
	if md["servedBy"] != "halogen" || md["backend"] != "npu" {
		t.Errorf("meta.llamaswap = %v", child.Meta)
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test -v -run 'TestProxy_ServedModelIsListed' ./internal/server/`
Expected: FAIL — `d1-2B missing from listing`.

- [ ] **Step 3: Emit a record per served model**

In `handleListModels`, inside the parent loop after the `IncludeAliasesInList` block:

```go
		for _, served := range s.cfg.ServedModels(id) {
			modelIDs[served.ID] = struct{}{}
			internalMetadata := map[string]any{"type": "model", "servedBy": id}
			data = append(data, newRecord(
				served.ID,
				served.Name,
				served.Description,
				served.Metadata,
				served.Capabilities,
				status,
				internalMetadata,
			))
		}
```

`served.Capabilities` goes straight to `newRecord` — the child is not a managed model, so there is nothing to merge from discovery, and `newRecord` already drops metadata keys the capability renderer owns.

- [ ] **Step 4: Run the test to verify it passes**

Run: `go test -v -run 'TestProxy_ServedModelIsListed' ./internal/server/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
gofmt -w internal/server/api.go internal/server/served_test.go
git add internal/server/api.go internal/server/served_test.go
git commit -m "server: list models an engine serves alongside its own"
```

---

### Task 3: Dispatch, filters, and load/unload by served id

**Files:**
- Modify: `internal/server/filters.go:110-130` (`resolveFilters`)
- Test: `internal/server/served_test.go` (append)

**Interfaces:**
- Consumes: `(*config.Config).ServedModel(id) (config.ServedModel, bool)` from Task 1; `RealModelName` returning the parent for a served id.
- Produces: no new exported names. Behaviour only: served ids dispatch to the parent's process with an untouched body, and skip the parent's `useModelName`/`filters`. `/upstream/<served id>/...` needs no code: it resolves through the same `RealModelName` before the path is forwarded, so it inherits this and is not separately tested.

- [ ] **Step 1: Write the failing tests**

Append to `internal/server/served_test.go`:

```go
func TestProxy_ServedModelDispatchesToParent(t *testing.T) {
	cfg, err := config.LoadConfigFromReader(strings.NewReader(`
models:
  halogen:
    proxy: http://127.0.0.1:8731
    useModelName: halogen-qwen3.8-flash-next
    serves:
      d1-2B:
        capabilities:
          out: [decisions]
`))
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	body := `{"model":"d1-2B","state":"a page","questions":{"refund":{"type":"noul"}}}`
	var gotBody string
	local := newStubRouter([]string{"halogen"}, "")
	local.serveHTTP = func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"model":"d1-2B","answers":{}}`))
	}
	s := newTestServerWithConfig(cfg, local, newStubRouter(nil, ""))

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/systemone", strings.NewReader(body))
	s.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(gotBody, `"model":"d1-2B"`) {
		t.Errorf("body model was rewritten: %s", gotBody)
	}
	if strings.Contains(gotBody, "halogen-qwen3.8-flash-next") {
		t.Errorf("parent useModelName leaked into the served request: %s", gotBody)
	}
}

func TestProxy_ServedModelUnlistedParentStillDispatches(t *testing.T) {
	// unlisted hides a model from the listing only.
	cfg, err := config.LoadConfigFromReader(strings.NewReader(`
models:
  halogen:
    proxy: http://127.0.0.1:8731
    unlisted: true
    serves:
      d1-2B: {}
`))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	s := newTestServerWithConfig(cfg, newStubRouter([]string{"halogen"}, `{"ok":true}`), newStubRouter(nil, ""))

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/systemone", strings.NewReader(`{"model":"d1-2B"}`))
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
}

func TestProxy_ServedModelUnloadTargetsParent(t *testing.T) {
	cfg, err := config.LoadConfigFromReader(strings.NewReader(`
models:
  halogen:
    proxy: http://127.0.0.1:8731
    serves:
      d1-2B: {}
`))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	local := newStubRouter([]string{"halogen"}, "")
	s := newTestServerWithConfig(cfg, local, newStubRouter(nil, ""))

	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/models/unload/d1-2B", nil))
	if got := strings.Join(local.unloadModels, ","); got != "halogen" {
		t.Fatalf("unloaded %q want halogen", got)
	}
}
```

Add `"io"` to the imports.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -v -run 'TestProxy_ServedModel' ./internal/server/`
Expected: `TestProxy_ServedModelIsListed` passes from Task 2 and the unload test passes once Task 1 resolves the id; `TestProxy_ServedModelDispatchesToParent` FAILs on the leaked `useModelName` — that failure is what Step 3 fixes.

- [ ] **Step 3: Skip the parent's request shaping for a served id**

`resolveFilters(cfg config.Config, requested string) (useModelName string, filters config.Filters, ok bool)` at `internal/server/filters.go:117`. Insert before the `RealModelName` lookup:

```go
	// A served model is another name the engine answers for: the parent's
	// useModelName and filters describe the parent's own body, not this one.
	if _, isServed := cfg.ServedModel(requested); isServed {
		return "", config.Filters{}, true
	}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -v -run 'TestProxy_ServedModel' ./internal/server/`
Expected: PASS, four tests.

- [ ] **Step 5: Commit**

```bash
gofmt -w internal/server/filters.go internal/server/served_test.go
git add internal/server/filters.go internal/server/served_test.go
git commit -m "server: dispatch served model ids to their engine without rewriting"
```

---

### Task 4: Documentation and schema

**Files:**
- Modify: `config-schema.json` (`models.*.properties`)
- Modify: `docs/config.example.yaml` (near the `capabilities` block of the halogen example, after line 588's `decisions` comment)
- Modify: `docs/kb/guides/model-runtime/capabilities-and-model-listings.md` (frontmatter `config_keys`, plus a section)
- Test: `internal/docagent` (existing `TestKB_FrontmatterIsValid`)

**Interfaces:**
- Consumes: the yaml shape from Task 1: `serves.<id>.{name, description, capabilities, metadata}`.
- Produces: nothing code-visible.

- [ ] **Step 1: Add the schema entry**

In `config-schema.json`, under the model object's `properties`, next to `capabilities`:

```json
"serves": {
  "type": "object",
  "description": "Further model names this model's engine also answers for. Each shares this model's process, cmd and ttl.",
  "additionalProperties": {
    "type": "object",
    "properties": {
      "name": { "type": "string" },
      "description": { "type": "string" },
      "capabilities": { "$ref": "#/definitions/capabilities" },
      "metadata": { "type": "object", "additionalProperties": true }
    }
  }
}
```

Use the same `$ref` the sibling `capabilities` property uses; if the schema inlines that object instead of referencing it, copy the inline shape.

- [ ] **Step 2: Add the example block**

`docs/config.example.yaml`, in a model that documents an engine serving one port:

```yaml
    # serves: further model names this engine also answers for on the same
    # port and process. Each is listed in /v1/models and dispatchable by the
    # name a client puts in the request body. It shares this model's cmd,
    # proxy and ttl: loading it loads this model, unloading it unloads this
    # model. No own cmd, proxy, filters or aliases.
    # serves:
    #   d1-2B:
    #     name: "d1-2B decisions"
    #     capabilities:
    #       in: [text, image]
    #       out: [decisions]   # served on /v1/systemone
    #       context: 2048
    #     metadata:
    #       backend: npu
    #       endpoints: ["/v1/systemone"]
```

- [ ] **Step 3: Extend the KB guide**

In `docs/kb/guides/model-runtime/capabilities-and-model-listings.md`: add `models.*.serves` to `config_keys`, bump `updated: 2026-10-31`, and add a section stating, in this order:

- an engine can answer for more than one model name on one port (halogen serves `d1-2B` on `/v1/systemone` beside its chat model);
- `serves:` lists them; each gets a `/v1/models` record with `meta.llamaswap.servedBy` naming the parent;
- its `context` is the only context clients see — never discovered, so declare it;
- one process: `ttl`, unload and health checks are the parent's, and `POST /api/models/unload/<served id>` stops the parent;
- the parent's `useModelName` and `filters` do not apply to a served id;
- metrics and the activity log attribute its requests to the parent.

- [ ] **Step 4: Verify the docs tests pass**

Run: `go test -run 'TestKB' ./internal/docagent/`
Expected: PASS — frontmatter valid, `config_keys` resolve against the schema. If it reports an unknown key, the schema edit from Step 1 is missing or misspelled.

- [ ] **Step 5: Commit**

```bash
git add config-schema.json docs/config.example.yaml docs/kb/guides/model-runtime/capabilities-and-model-listings.md
git commit -m "docs: document models.*.serves for engines with more than one model"
```

---

### Task 5: Full verification and the live config

**Files:**
- Modify: `/home/rute/llama-swap-ws/llama-swap.yaml` (the halogen entry)

**Interfaces:**
- Consumes: everything above.
- Produces: a running llama-swap that lists and routes `d1-2B`.

- [ ] **Step 1: Run the wider suite**

Run: `make test-dev`
Expected: `ok` for every package, no failures. Fix regressions before continuing; do not commit fixes into this task's commit if they belong to an earlier one.

- [ ] **Step 2: Add the block to the live config**

In `/home/rute/llama-swap-ws/llama-swap.yaml` under `models.halogen`, after `proxy:`:

```yaml
    serves:
      d1-2B:
        name: "d1-2B decisions"
        capabilities:
          in: [text, image]
          out: [decisions]
          context: 2048
        metadata:
          backend: npu
          task: sets
          source: /models/d1-2B
          endpoints: ["/v1/systemone"]
```

- [ ] **Step 3: Verify the listing and the route against the live server**

Run:

```bash
curl -s localhost:8080/v1/models | jq '.data[] | select(.id=="d1-2B")'
curl -s -X POST localhost:8080/v1/systemone \
  -H 'Content-Type: application/json' \
  -d '{"model":"d1-2B","state":"I want my money back for order 4471","questions":{"refund":{"type":"noul","question":"Should this order be refunded?"}}}'
```

Expected: the listing shows `context_length: 2048`, `meta.llamaswap.servedBy: "halogen"`; the POST returns 200 with `answers.refund.type == "noul"`, where the same POST returned `404 no router for requested model` before this change.

- [ ] **Step 4: Commit the repo work**

```bash
git add -A
git commit -m "config: serve halogen's d1-2B model through its own name"
```

- [ ] **Step 5: Run the pre-commit gate**

Run: `make test-all`
Expected: PASS (Go, UI, docs).
