package testutil

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCIWorkflowKeepsHostedRunnerDemandLow(t *testing.T) {
	data, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		On          map[string]struct{ Branches []string } `yaml:"on"`
		Concurrency struct {
			Group            string
			CancelInProgress bool `yaml:"cancel-in-progress"`
		}
		Jobs map[string]struct {
			RunsOn   string `yaml:"runs-on"`
			Strategy struct {
				Matrix struct{ OS []string }
			}
			Steps []struct{ If, Run string }
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}

	// A feature branch with a PR should request one matrix, not two.
	if branches := workflow.On["push"].Branches; !slices.Equal(branches, []string{"main"}) {
		t.Fatalf("push branches = %q, want only main", branches)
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
		"runner.os == 'Linux'": "go tool dev check",
		"runner.os != 'Linux'": "go tool dev check --skip-race",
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
