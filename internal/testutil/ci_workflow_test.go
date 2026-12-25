package testutil

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type ciWorkflow struct {
	On          map[string]yaml.Node `yaml:"on"`
	Concurrency struct {
		Group            string
		CancelInProgress bool `yaml:"cancel-in-progress"`
	}
	Jobs map[string]struct {
		RunsOn   string `yaml:"runs-on"`
		Strategy struct {
			Matrix struct{ OS []string }
		}
		Steps []struct{ ID, If, Run string }
	}
}

func readWorkflow(t *testing.T, name string) ciWorkflow {
	t.Helper()
	data, err := os.ReadFile("../../.github/workflows/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var workflow ciWorkflow
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return workflow
}

func TestCIWorkflowKeepsHostedRunnerDemandLow(t *testing.T) {
	workflow := readWorkflow(t, "ci.yml")
	// A feature branch with a PR should request one matrix, not two.
	pushNode := workflow.On["push"]
	var push struct{ Branches []string }
	if err := pushNode.Decode(&push); err != nil {
		t.Fatalf("decode push trigger: %v", err)
	}
	if !slices.Equal(push.Branches, []string{"main"}) {
		t.Fatalf("push branches = %q, want only main", push.Branches)
	}
	if _, ok := workflow.On["pull_request"]; !ok {
		t.Fatal("ci workflow must run on pull_request")
	}
	const wantGroup = "ci-${{ github.event.pull_request.number || github.ref }}"
	if workflow.Concurrency.Group != wantGroup || !workflow.Concurrency.CancelInProgress {
		t.Fatalf("concurrency = %+v, want group %q with cancel-in-progress", workflow.Concurrency, wantGroup)
	}

	job := workflow.Jobs["ci"]
	runners := job.Strategy.Matrix.OS
	slices.Sort(runners)
	if job.RunsOn != "${{ matrix.os }}" || !slices.Equal(runners, []string{"macos-latest", "ubuntu-latest", "windows-latest"}) {
		t.Fatalf("runs-on %q with matrix %q, want one job per supported platform", job.RunsOn, runners)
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
		if _, exists := gotChecks[step.If]; exists {
			t.Fatalf("duplicate check step for condition %q", step.If)
		}
		gotChecks[step.If] = run
	}
	if !maps.Equal(gotChecks, wantChecks) {
		t.Fatalf("check steps = %q, want %q", gotChecks, wantChecks)
	}
}

func TestStressWorkflowKeepsMacOSRaceCoverage(t *testing.T) {
	workflow := readWorkflow(t, "stress.yml")
	if len(workflow.On["schedule"].Content) == 0 || len(workflow.On) != 2 {
		t.Fatal("stress checks must run only on a schedule or manual dispatch")
	}
	if _, ok := workflow.On["workflow_dispatch"]; !ok {
		t.Fatal("missing manual stress trigger")
	}
	profiles := workflow.Jobs["profiles"]
	if profiles.RunsOn != "${{ matrix.os }}" || !slices.Contains(profiles.Strategy.Matrix.OS, "macos-latest") {
		t.Fatal("stress workflow must allocate a macOS runner for race tests")
	}
	// A timing profile can fail under load. That must not suppress the race suite.
	setupSeen := false
	for _, step := range profiles.Steps {
		if step.ID == "setup_go" {
			setupSeen = true
		}
		if strings.TrimSpace(step.Run) == "go test -race ./... -count=1" {
			if !setupSeen || step.If != "runner.os == 'macOS' && !cancelled() && steps.setup_go.outcome == 'success'" {
				t.Fatalf("macOS race suite must run after successful setup even if a profile fails; got condition %q", step.If)
			}
			return
		}
	}
	t.Fatal("stress workflow must run the full macOS race suite")
}
