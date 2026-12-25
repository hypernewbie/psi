package testutil

import (
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type ciWorkflow struct {
	On          map[string]yaml.Node `yaml:"on"`
	Concurrency struct {
		Group            string `yaml:"group"`
		CancelInProgress bool   `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Jobs map[string]struct {
		Strategy struct {
			Matrix struct {
				OS []string `yaml:"os"`
			} `yaml:"matrix"`
		} `yaml:"strategy"`
		Steps []workflowStep `yaml:"steps"`
	} `yaml:"jobs"`
}

type workflowStep struct {
	If  string `yaml:"if"`
	Run string `yaml:"run"`
}

func decodeWorkflowYAML(t *testing.T, path string, target any) {
	t.Helper()
	data, err := fs.ReadFile(os.DirFS("../.."), path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := yaml.Unmarshal(data, target); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
}

func TestCIWorkflowKeepsHostedRunnerDemandLow(t *testing.T) {
	var workflow ciWorkflow
	decodeWorkflowYAML(t, ".github/workflows/ci.yml", &workflow)

	pushNode, ok := workflow.On["push"]
	if !ok {
		t.Fatal("ci workflow has no push trigger")
	}
	var push struct {
		Branches []string `yaml:"branches"`
	}
	if err := pushNode.Decode(&push); err != nil {
		t.Fatalf("decode push trigger: %v", err)
	}
	if !reflect.DeepEqual(push.Branches, []string{"main"}) {
		t.Fatalf("push branches = %q, want only main", push.Branches)
	}
	if _, ok := workflow.On["pull_request"]; !ok {
		t.Fatal("ci workflow must run on pull_request")
	}

	// Superseded PR and branch runs must yield their runner slots.
	const wantGroup = "ci-${{ github.event.pull_request.number || github.ref }}"
	if workflow.Concurrency.Group != wantGroup || !workflow.Concurrency.CancelInProgress {
		t.Fatalf("concurrency = %+v, want group %q with cancel-in-progress", workflow.Concurrency, wantGroup)
	}

	job, ok := workflow.Jobs["ci"]
	if !ok {
		t.Fatal("ci workflow has no ci job")
	}
	if !reflect.DeepEqual(job.Strategy.Matrix.OS, []string{"ubuntu-latest", "windows-latest", "macos-latest"}) {
		t.Fatalf("matrix os = %q, want all three supported platforms", job.Strategy.Matrix.OS)
	}

	wantChecks := map[string]string{
		"runner.os == 'Linux'":   "go tool dev check",
		"runner.os == 'macOS'":   "go tool dev check --skip-race",
		"runner.os == 'Windows'": "go tool dev check --skip-race",
	}
	gotChecks := map[string]string{}
	for _, step := range job.Steps {
		run := strings.TrimSpace(step.Run)
		if !strings.HasPrefix(run, "go tool dev check") {
			continue
		}
		condition := strings.TrimSpace(step.If)
		if _, exists := gotChecks[condition]; exists {
			t.Fatalf("duplicate check step for condition %q", condition)
		}
		gotChecks[condition] = run
	}
	if !reflect.DeepEqual(gotChecks, wantChecks) {
		t.Fatalf("check steps = %q, want %q", gotChecks, wantChecks)
	}
}

func TestStressWorkflowKeepsMacOSRaceCoverage(t *testing.T) {
	var workflow struct {
		Jobs map[string]struct {
			Steps []workflowStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	decodeWorkflowYAML(t, ".github/workflows/stress.yml", &workflow)

	profiles, ok := workflow.Jobs["profiles"]
	if !ok {
		t.Fatal("stress workflow has no profiles job")
	}
	found := false
	for _, step := range profiles.Steps {
		if strings.TrimSpace(step.If) == "runner.os == 'macOS'" &&
			strings.TrimSpace(step.Run) == "go test -race ./... -count=1" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("stress workflow must run the full macOS race suite")
	}
}
