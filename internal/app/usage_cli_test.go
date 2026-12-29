package app

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

func TestCLIUsageArgumentsDoNotLoadConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{name: "OpenRouter help", args: []string{"--help", "--provider", "openrouter"}},
		{name: "bare", code: 2},
		{name: "unknown option", args: []string{"--bogus"}, code: 2},
		{name: "empty provider", args: []string{"--provider="}, code: 2},
		{name: "repeated provider", args: []string{"--provider", "zai", "--provider", "zai"}, code: 2},
		{name: "unsupported provider with help", args: []string{"--help", "--provider", "fictional"}, code: 2},
		{name: "inline, reordered and empty tail", args: []string{"--json", "--provider=ZAI", "--help", "--"}},
		{name: "missing value", args: []string{"--help", "--provider"}, code: 2},
		{name: "flag for value", args: []string{"--provider", "--help"}, code: 2},
		{name: "separator for value", args: []string{"--provider", "--", "zai"}, code: 2},
		{name: "tail", args: []string{"--help", "--", "--json"}, code: 2},
		{name: "positional", args: []string{"zai", "--help"}, code: 2},
		{name: "help with invalid option", args: []string{"--help", "--bogus"}, code: 2},
		{name: "help", args: []string{"--help"}, code: 0},
		{name: "help with valid provider", args: []string{"--help", "--provider", "ZAI"}, code: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			loads := 0
			err := runUsageCLI(tc.args, &stdout, &stderr, t.TempDir(), func(string) (*config.ModelsFile, error) {
				loads++
				return nil, nil
			}, nil)
			if tc.code == 0 {
				if err != nil {
					t.Fatalf("runUsageCLI error = %v", err)
				}
			} else if code, ok := UsageCLIExitCode(err); !ok || code != tc.code {
				t.Fatalf("exit = %d/%t, want %d (err %v)", code, ok, tc.code, err)
			}
			if loads != 0 {
				t.Fatalf("configuration loaded %d times", loads)
			}
			if tc.code == 0 {
				if !strings.Contains(stdout.String(), "Usage: psi usage") || stderr.Len() != 0 {
					t.Fatalf("help streams: stdout=%q stderr=%q", stdout.String(), stderr.String())
				}
			} else if stdout.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("argument streams: stdout=%q stderr=%q", stdout.String(), stderr.String())
			}
		})
	}
}

func TestCLIUsagePreservesPromptPaths(t *testing.T) {
	for _, args := range [][]string{{"--", "usage"}, {"--provider", "zai", "usage"}} {
		err := Run(args, "test")
		if err == nil || !strings.Contains(err.Error(), "noninteractive input") {
			t.Fatalf("Run(%q) = %v, want ordinary prompt/TUI path", args, err)
		}
	}
}

func TestCLIUsageZAIWeeklyOnlyAndCredentialRechecks(t *testing.T) {
	t.Run("weekly only succeeds and preserves auth and session state", func(t *testing.T) {
		agentDir := t.TempDir()
		authPath := filepath.Join(agentDir, "auth.json")
		const auth = `{"zai":{"type":"api_key","key":"fixture-zai-key"}}`
		if err := os.WriteFile(authPath, []byte(auth), 0600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		lookups := 0
		err := runUsageCLI([]string{"--provider", "ZAI"}, &stdout, &stderr, agentDir, config.LoadModels, func(ctx context.Context, capture usageCapture, _ time.Time) (provider.QuotaUsageResult, usageReason) {
			lookups++
			capture.checkPlan = func(_ context.Context, id, key string, _ time.Time) provider.QuotaUsageResult {
				if id != "zai" || key != "fixture-zai-key" {
					t.Errorf("fetch identity = %q/%q", id, key)
				}
				weekly := 40.0
				return provider.QuotaUsageResult{Outcome: provider.QuotaUsageSupported, Status: http.StatusOK, Plan: &provider.PlanWindows{Weekly: &weekly}}
			}
			return lookupUsage(ctx, capture, time.Time{})
		})
		if err != nil {
			t.Fatalf("runUsageCLI error = %v; stderr=%q", err, stderr.String())
		}
		if lookups != 1 || !strings.Contains(stdout.String(), "Z.AI") || !strings.Contains(stdout.String(), "5 hour   unavailable") || !strings.Contains(stdout.String(), "Weekly   60% left") || stderr.Len() != 0 {
			t.Fatalf("output/calls = %q / %q / %d", stdout.String(), stderr.String(), lookups)
		}
		gotAuth, err := os.ReadFile(authPath)
		if err != nil || string(gotAuth) != auth {
			t.Fatalf("auth changed: %q, err=%v", gotAuth, err)
		}
		entries, err := os.ReadDir(agentDir)
		if err != nil || len(entries) != 1 || entries[0].Name() != "auth.json" {
			t.Fatalf("unexpected profile artifacts: %v, err=%v", entries, err)
		}
	})

	t.Run("configured key changed during fetch discards reading", func(t *testing.T) {
		agentDir := t.TempDir()
		modelsPath := filepath.Join(agentDir, "models.json")
		writeModels := func(key string) {
			t.Helper()
			contents := `{"providers":{"zai":{"apiKey":"` + key + `"}}}`
			if err := os.WriteFile(modelsPath, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
		}
		writeModels("fixture-before")
		var stdout, stderr bytes.Buffer
		err := runUsageCLI([]string{"--provider", "zai"}, &stdout, &stderr, agentDir, config.LoadModels, func(ctx context.Context, capture usageCapture, _ time.Time) (provider.QuotaUsageResult, usageReason) {
			capture.checkPlan = func(context.Context, string, string, time.Time) provider.QuotaUsageResult {
				writeModels("fixture-after")
				return zaiPlanSample(10, 20)
			}
			return lookupUsage(ctx, capture, time.Time{})
		})
		if code, ok := UsageCLIExitCode(err); !ok || code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), string(usageReasonChangedKey)) {
			t.Fatalf("exit/output = %v / %q / %q", err, stdout.String(), stderr.String())
		}
	})

	t.Run("stored key changed during fetch discards reading", func(t *testing.T) {
		agentDir := t.TempDir()
		authPath := filepath.Join(agentDir, "auth.json")
		writeAuth := func(key string) {
			t.Helper()
			contents := `{"zai":{"type":"api_key","key":"` + key + `"}}`
			if err := os.WriteFile(authPath, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
		}
		writeAuth("fixture-before")
		var stdout, stderr bytes.Buffer
		err := runUsageCLI([]string{"--provider", "zai"}, &stdout, &stderr, agentDir, config.LoadModels, func(ctx context.Context, capture usageCapture, _ time.Time) (provider.QuotaUsageResult, usageReason) {
			capture.checkPlan = func(context.Context, string, string, time.Time) provider.QuotaUsageResult {
				writeAuth("fixture-after")
				return zaiPlanSample(10, 20)
			}
			return lookupUsage(ctx, capture, time.Time{})
		})
		if code, ok := UsageCLIExitCode(err); !ok || code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), string(usageReasonChangedKey)) {
			t.Fatalf("exit/output = %v / %q / %q", err, stdout.String(), stderr.String())
		}
	})
}

func TestCLIUsageIneligibleRouteStopsBeforeLookup(t *testing.T) {
	agentDir := t.TempDir()
	modelsPath := filepath.Join(agentDir, "models.json")
	contents := `{"providers":{"zai":{"baseUrl":"https://not-the-provider.example"}}}`
	if err := os.WriteFile(modelsPath, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	lookups := 0
	err := runUsageCLI([]string{"--provider", "zai"}, &stdout, &stderr, agentDir, config.LoadModels, func(context.Context, usageCapture, time.Time) (provider.QuotaUsageResult, usageReason) {
		lookups++
		return zaiPlanSample(10, 20), ""
	})
	if code, ok := UsageCLIExitCode(err); !ok || code != 1 || lookups != 0 || stdout.Len() != 0 || !strings.Contains(stderr.String(), string(usageReasonIneligible)) {
		t.Fatalf("exit/calls/output = %v / %d / %q / %q", err, lookups, stdout.String(), stderr.String())
	}
}
