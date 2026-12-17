package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// TestScenarioYamlParses is the local syntax gate for the chainsaw scenarios:
// every scenario directory must exist with a chainsaw-test.yaml, and every
// YAML file under scenarios/ must parse as a single document. Real cluster
// behavior is verified by running chainsaw on a kind/minikube cluster; this
// test only guarantees the scenarios are well-formed.
func TestScenarioYamlParses(t *testing.T) {
	scenariosDir := "scenarios"

	want := []string{
		"log-action",
		"evict-action",
		"delete-action",
		"below-threshold",
		"annotation-override",
	}
	for _, name := range want {
		p := filepath.Join(scenariosDir, name, "chainsaw-test.yaml")
		if _, err := os.Stat(p); err != nil {
			t.Errorf("missing scenario %s: %v", p, err)
		}
	}

	walkErr := filepath.Walk(scenariosDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".yaml") && !strings.HasSuffix(path, ".yml") {
			return nil
		}

		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		var doc any
		if unmarshalErr := yaml.Unmarshal(data, &doc); unmarshalErr != nil {
			t.Errorf("%s: yaml parse error: %v", path, unmarshalErr)
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk %s: %v", scenariosDir, walkErr)
	}
}
