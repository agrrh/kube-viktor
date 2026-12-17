package exprgate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jmespath-community/go-jmespath/pkg/parsing"
	"sigs.k8s.io/yaml"
)

// TestScenarioExpressionsCompile is the expression-compilation gate for the
// chainsaw scenarios. Every parenthesized assertion-tree key ((expr): true)
// found anywhere in a scenario YAML must compile with the same jmespath
// parser that chainsaw v0.2.15's default (jp) compiler feeds statements to
// (kyverno-json jp.Compiler.Compile → parsing.Parser.Parse). chainsaw lint
// validates the JSON schema only, and the yaml gate only parses documents:
// neither compiles expressions. Numeric literals in comparisons are exactly
// the trap — the jmespath parser has no primary-expression case for numbers
// (readyReplicas == 1 fails at runtime on the first assert poll, after the
// schema passed).
func TestScenarioExpressionsCompile(t *testing.T) {
	scenariosDir := "../scenarios"

	compiled := 0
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
			t.Errorf("%s: read error: %v", path, readErr)
			return nil
		}
		var doc any
		if unmarshalErr := yaml.Unmarshal(data, &doc); unmarshalErr != nil {
			// The yaml gate owns parse errors; skip here.
			return nil
		}

		parser := parsing.NewParser()
		var walkNode func(node any)
		walkNode = func(node any) {
			switch n := node.(type) {
			case map[string]any:
				for key, value := range n {
					if expr, ok := expressionKey(key); ok {
						if _, compileErr := parser.Parse(expr); compileErr != nil {
							t.Errorf("%s: expression %q does not compile with the chainsaw default (jp) compiler: %v", path, expr, compileErr)
						} else {
							compiled++
						}
					}
					walkNode(value)
				}
			case []any:
				for _, item := range n {
					walkNode(item)
				}
			}
		}
		walkNode(doc)
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk %s: %v", scenariosDir, walkErr)
	}

	if compiled == 0 {
		t.Errorf("no expressions found under %s — the gate would pass vacuously", scenariosDir)
	}
	t.Logf("compiled %d expression(s) from %s", compiled, scenariosDir)
}

// expressionKey reports whether key is a parenthesized assertion-tree
// expression key ((expr): true) and returns the inner expression.
func expressionKey(key string) (string, bool) {
	if len(key) < 3 || !strings.HasPrefix(key, "(") || !strings.HasSuffix(key, ")") {
		return "", false
	}
	inner := strings.TrimSpace(key[1 : len(key)-1])
	if inner == "" {
		return "", false
	}
	return inner, true
}
