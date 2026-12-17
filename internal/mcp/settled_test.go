package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func writeSettledConfig(t *testing.T, path string, servers map[string]any) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestManagerWaitSettledReportsReadyFailedAndDisabled(t *testing.T) {
	server := httpFixture(t)
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)

	dir := t.TempDir()
	path := filepath.Join(dir, "mcp.json")
	writeSettledConfig(t, path, map[string]any{
		"healthy": map[string]any{"url": httpServer.URL, "timeout": 5},
		"broken":  map[string]any{"command": filepath.Join(dir, "missing-mcp-command"), "timeout": 5},
		"off":     map[string]any{"command": filepath.Join(dir, "never-started"), "enabled": false},
	})
	manager := NewManager(Options{Input: Input{UserPath: path, Cwd: dir}})
	manager.Start()
	t.Cleanup(func() {
		manager.Stop()
		manager.Wait()
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	snapshot, settled := manager.WaitSettled(ctx)
	if !settled {
		t.Fatalf("manager did not settle: %+v", manager.Snapshot().Servers)
	}
	if snapshot == nil || !snapshot.ConfigLoaded {
		t.Fatalf("settled snapshot does not record its config read: %+v", snapshot)
	}
	// Cancellation must take precedence even when a terminal snapshot is available.
	cancel()
	if _, ok := manager.WaitSettled(ctx); ok {
		t.Fatal("cancelled wait reported a successful health check")
	}
	statuses := map[string]ServerStatus{}
	for _, status := range snapshot.Servers {
		statuses[status.Name] = status
	}
	if got := statuses["healthy"]; got.State != serverStateReady || got.Source != "user" || got.Discovered == 0 {
		t.Fatalf("healthy status = %+v", got)
	}
	if got := statuses["broken"]; got.State != serverStateFailed || got.ErrorClass == "" {
		t.Fatalf("broken status = %+v", got)
	}
	if got := statuses["off"]; got.State != serverStateDisabled {
		t.Fatalf("disabled status = %+v", got)
	}
}

func TestManagerSetupBudgetBoundsStalledSetup(t *testing.T) {
	for _, test := range []struct {
		name               string
		configured, budget time.Duration
		want               time.Duration
	}{
		{name: "budget is shorter", configured: 60 * time.Second, budget: 30 * time.Second, want: 30 * time.Second},
		{name: "configured timeout is shorter", configured: 5 * time.Second, budget: 30 * time.Second, want: 5 * time.Second},
		{name: "interactive timeout is unchanged", configured: 60 * time.Second, want: 60 * time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := setupContext(context.Background(), test.configured, test.budget)
				defer cancel()
				deadline, ok := ctx.Deadline()
				if !ok || !deadline.Equal(time.Now().Add(test.want)) {
					t.Fatalf("setup deadline = %v, want %v from fake now", deadline, test.want)
				}
				<-ctx.Done()
				if ctx.Err() != context.DeadlineExceeded {
					t.Fatalf("setup context error = %v, want deadline exceeded", ctx.Err())
				}
			})
		})
	}
}
