package testutil

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestGoBaselineMatchesWorkflowsAndDocs keeps go.mod, workflow setup-go
// versions, and user-facing Go prerequisites on one supported line.
func TestGoBaselineMatchesWorkflowsAndDocs(t *testing.T) {
	goMod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^go (\d+)\.(\d+)\.\d+$`).FindSubmatch(goMod)
	if match == nil {
		t.Fatal("go.mod must declare a Go version")
	}
	goLine := string(match[1]) + "." + string(match[2])
	toolchainMatch := regexp.MustCompile(`(?m)^toolchain (go\d+\.\d+\.\d+)$`).FindSubmatch(goMod)
	if toolchainMatch == nil {
		t.Fatal("go.mod must declare a toolchain")
	}
	toolchain := string(toolchainMatch[1])
	if !strings.HasPrefix(toolchain, "go"+goLine+".") {
		t.Fatalf("go.mod toolchain %q must match Go %s", toolchain, goLine)
	}
	wantSetupGo := strings.TrimPrefix(toolchain, "go")

	for _, name := range []string{"ci.yml", "stress.yml", "release-proof.yml"} {
		data, err := os.ReadFile(filepath.Join("../../.github/workflows", name))
		if err != nil {
			t.Fatal(err)
		}
		var workflow struct {
			Jobs map[string]struct {
				Steps []struct {
					Uses string
					With map[string]any
				}
			}
		}
		if err := yaml.Unmarshal(data, &workflow); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		found := 0
		for _, job := range workflow.Jobs {
			for _, step := range job.Steps {
				if !strings.HasPrefix(step.Uses, "actions/setup-go@") {
					continue
				}
				found++
				got, _ := step.With["go-version"].(string)
				if got != wantSetupGo {
					t.Errorf("%s setup-go go-version = %q, want %q", name, got, wantSetupGo)
				}
			}
		}
		if found == 0 {
			t.Errorf("%s has no actions/setup-go step", name)
		}
	}

	wantDoc := "Go " + goLine + " or later"
	for _, path := range []string{"../../README.md", "../../docs/quickstart.md", "../../docs/development/release-proof.md", "../../cmd/dev/main.go"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), wantDoc) {
			t.Errorf("%s must state %q", path, wantDoc)
		}
	}
}
