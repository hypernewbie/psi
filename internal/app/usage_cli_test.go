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
		{name: "bare", code: 2},
		{name: "unknown option", args: []string{"--bogus"}, code: 2},
		{name: "empty provider", args: []string{"--provider="}, code: 2},
		{name: "repeated provider", args: []string{"--provider", "zai", "--provider", "zai"}, code: 2},
		{name: "unsupported provider with help", args: []string{"--help", "--provider", "fictional"}, code: 2},
		{name: "inline, reordered and empty tail", args: []string{"--json", "--provider=ZAI", "--help", "--"}},
		{name: "consent first", args: []string{"--allow-custom-endpoint", "--provider=zai", "--help", "--"}},
		{name: "consent last", args: []string{"--help", "--provider=zai", "--allow-custom-endpoint", "--"}},
		{name: "consent as value", args: []string{"--help", "--provider", "--allow-custom-endpoint"}, code: 2},
		{name: "invalid consent", args: []string{"--help", "--allow-custom-endpoint=invalid"}, code: 2},
		{name: "consent repeated provider", args: []string{"--help", "--provider=zai", "--allow-custom-endpoint", "--provider=zai"}, code: 2},
		{name: "consent in tail", args: []string{"--help", "--", "--allow-custom-endpoint"}, code: 2},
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

func TestCLIUsageZAIWeeklyOnlyAndCredentialRechecks(t *testing.T) {
	clearProviderAPIKeys(t)
	t.Run("weekly only succeeds and preserves auth and session state", func(t *testing.T) {
		agentDir := t.TempDir()
		authPath := filepath.Join(agentDir, "auth.json")
		const auth = `{"zai":{"type":"api_key","key":"fixture-zai-key"}}`
		if err := os.WriteFile(authPath, []byte(auth), 0600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		fetches := 0
		err := runUsageCLI([]string{"--provider", "ZAI"}, &stdout, &stderr, agentDir, config.LoadModels, func(ctx context.Context, capture usageCapture, _ time.Time) (provider.QuotaUsageResult, usageReason) {
			capture.checkPlan = func(_ context.Context, id, key string, _ time.Time) provider.QuotaUsageResult {
				fetches++
				if id != "zai" || key != "fixture-zai-key" {
					t.Errorf("fetch identity = %q/%q", id, key)
				}
				return zaiWeeklyOnlySample(40)
			}
			return lookupUsage(ctx, capture, time.Time{})
		})
		if err != nil {
			t.Fatalf("runUsageCLI error = %v; stderr=%q", err, stderr.String())
		}
		const want = "Z.AI\n  5 hour   unavailable\n  Weekly   60% left\n"
		if fetches != 1 || stdout.String() != want || stderr.Len() != 0 {
			t.Fatalf("output/fetches = %q / %q / %d", stdout.String(), stderr.String(), fetches)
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

func TestCLIUsageHTTPTimeout(t *testing.T) {
	t.Setenv("ZAI_API_KEY", zaiUsageKey)
	lookup := func(ctx context.Context, capture usageCapture, notBefore time.Time) (provider.QuotaUsageResult, usageReason) {
		capture.checkPlan = func(context.Context, string, string, time.Time) provider.QuotaUsageResult {
			return provider.QuotaUsageResult{Status: http.StatusRequestTimeout, Outcome: provider.QuotaUsageTemporarilyUnavailable}
		}
		return lookupUsage(ctx, capture, notBefore)
	}
	run := func(args ...string) (string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		err := runUsageCLI(args, &stdout, &stderr, t.TempDir(), config.LoadModels, lookup)
		if code, ok := UsageCLIExitCode(err); !ok || code != 1 {
			t.Fatalf("args=%v exit=%v", args, err)
		}
		return stdout.String(), stderr.String()
	}
	stdout, stderr := run("--provider", "zai")
	if stdout != "" || stderr != "psi usage: Z.AI: request timed out\n" {
		t.Errorf("stdout=%q stderr=%q", stdout, stderr)
	}
	stdout, stderr = run("--provider", "zai", "--json")
	assertUsageProvider(t, stdout, "zai", `{"name":"Z.AI","status":"error","code":"timeout"}`)
	if stderr != "" {
		t.Errorf("unexpected stderr: %q", stderr)
	}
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
	lookup := func(context.Context, usageCapture, time.Time) (provider.QuotaUsageResult, usageReason) {
		lookups++
		return zaiPlanSample(10, 20), ""
	}
	err := runUsageCLI([]string{"--provider", "zai"}, &stdout, &stderr, agentDir, config.LoadModels, lookup)
	if !strings.Contains(stderr.String(), "directly to Z.AI, not the gateway") || !strings.Contains(stderr.String(), "--allow-custom-endpoint") || strings.Contains(stderr.String(), "not-the-provider.example") {
		t.Fatal("missing or unsafe gateway consent instructions")
	}
	if code, ok := UsageCLIExitCode(err); !ok || code != 1 || lookups != 0 || stdout.Len() != 0 || !strings.Contains(stderr.String(), string(usageReasonIneligible)) {
		t.Fatalf("exit/calls/output = %v / %d / %q / %q", err, lookups, stdout.String(), stderr.String())
	}
	stderr.Reset()
	writeAppFile(t, modelsPath, `{"providers":{"zai":{"authHeader":true}}}`)
	err = runUsageCLI([]string{"--provider=zai"}, &stdout, &stderr, agentDir, config.LoadModels, lookup)
	if code, _ := UsageCLIExitCode(err); code != 1 || lookups != 0 || stdout.Len() != 0 || strings.Contains(stderr.String(), "--allow-custom-endpoint") {
		t.Fatal("hard refusal must not suggest consent")
	}
}
