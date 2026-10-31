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
