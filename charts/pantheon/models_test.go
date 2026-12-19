package pantheon

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/janpuc/pantheon/internal/router"
)

// The values schema must accept everything a model can say in the config, and the server must
// read it back. A model that carries family, traits and pricing is what home-ops deploys.
func TestModelsWithFamilyTraitsAndPricingPassTheSchemaAndReachTheServer(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	values := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(values, []byte(`models:
  - id: vendor/test-model-a
    displayName: model a
    tier: workhorse
    family: vendor-a
    omitTemperature: true
    anthropicWire: true
    chatML: true
    pricing: {inputPerMTok: 3, cachedPerMTok: 0.3, outputPerMTok: 15}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), helm, "template", "pantheon", ".", "-f", values, "-s", "templates/configmap.yaml").CombinedOutput()
	if err != nil {
		t.Fatalf("the schema rejects a model with traits and pricing: %v\n%s", err, out)
	}
	var cm struct{ Data map[string]string }
	if err := yaml.Unmarshal(out, &cm); err != nil {
		t.Fatal(err)
	}
	models, err := router.ParseModelsConfigYAML([]byte(cm.Data["config.yaml"]))
	if err != nil || len(models) != 1 {
		t.Fatalf("models = %+v, %v", models, err)
	}
	m := models[0]
	if m.Family != "vendor-a" || !m.OmitTemperature || !m.AnthropicWire || !m.ChatML || m.Price == nil || m.Price.OutputPerMTok != 15 {
		t.Fatalf("the server did not read the model back: %+v", m)
	}
}
