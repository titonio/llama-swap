package config

import (
	"strings"
	"testing"
)

func loadServedConfig(t *testing.T, yaml string) (Config, error) {
	t.Helper()
	return LoadConfigFromReader(strings.NewReader(yaml))
}

func TestConfig_ServedModelResolvesToParent(t *testing.T) {
	cfg, err := loadServedConfig(t, `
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
    cmd: serve --port ${PORT}
    proxy: http://127.0.0.1:8731
    serves:
      "": {}
`,
		"parent id": `
models:
  halogen:
    cmd: serve --port ${PORT}
    proxy: http://127.0.0.1:8731
    serves:
      halogen: {}
`,
		"model id": `
models:
  halogen:
    cmd: serve --port ${PORT}
    proxy: http://127.0.0.1:8731
    serves:
      other: {}
  other:
    cmd: serve --port ${PORT}
    proxy: http://127.0.0.1:8732
`,
		"alias": `
models:
  halogen:
    cmd: serve --port ${PORT}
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
    cmd: serve --port ${PORT}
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
