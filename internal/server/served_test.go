package server

import (
	"encoding/json"
	"io"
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
    cmd: serve --port ${PORT}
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

func TestProxy_ServedModelDispatchesToParent(t *testing.T) {
	cfg, err := config.LoadConfigFromReader(strings.NewReader(`
models:
  halogen:
    cmd: serve --port ${PORT}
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
    cmd: serve --port ${PORT}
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
    cmd: serve --port ${PORT}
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
