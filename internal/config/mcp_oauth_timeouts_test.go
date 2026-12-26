package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMCPOAuthTimeoutsAreUserOnly(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "settings.json")
	project := filepath.Join(dir, "project.json")
	if err := os.WriteFile(user, []byte(`{"timeouts":{"otherSubsystem":{},"mcpOAuth":{"consent":30.5,"refresh":23,"request":19,"dial":7,"storeLock":8,"cleanup":9}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(project, []byte(`{"timeouts":{"mcpOAuth":{"consent":1,"callbackShutdown":null}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSettings(user, project, true)
	if err != nil {
		t.Fatal(err)
	}
	want := MCPOAuthTimeouts{
		Consent: 30500 * time.Millisecond, Refresh: 23 * time.Second,
		Request: 19 * time.Second, Dial: 7 * time.Second, StoreLock: 8 * time.Second,
		Cleanup: 9 * time.Second, CallbackShutdown: time.Second,
	}
	if got := loaded.Settings.MCPOAuthTimeouts; got != want {
		t.Fatalf("OAuth timeouts = %+v, want %+v", got, want)
	}
	if got := loaded.Settings.Warnings; len(got) != 1 || !strings.Contains(got[0], "timeouts.mcpOAuth is user-only") {
		t.Fatalf("project setting warnings = %q", got)
	}
}

func TestMCPOAuthTimeoutsRejectInvalidSettings(t *testing.T) {
	for _, tc := range []struct {
		json string
		key  string
	}{
		{`{"timeouts":null}`, "timeouts"},
		{`{"timeouts":{"mcpOAuth":[]}}`, "timeouts.mcpOAuth"},
		{`{"timeouts":{"mcpOAuth":{"consent":0}}}`, "timeouts.mcpOAuth.consent"},
		{`{"timeouts":{"mcpOAuth":{"request":-1}}}`, "timeouts.mcpOAuth.request"},
		{`{"timeouts":{"mcpOAuth":{"cleanup":"5"}}}`, "timeouts.mcpOAuth.cleanup"},
		{`{"timeouts":{"mcpOAuth":{"dial":1e-10}}}`, "timeouts.mcpOAuth.dial"},
		{`{"timeouts":{"mcpOAuth":{"storeLock":1e20}}}`, "timeouts.mcpOAuth.storeLock"},
		{`{"timeouts":{"mcpOAuth":{"callbackShutdown":null}}}`, "timeouts.mcpOAuth.callbackShutdown"},
		{`{"timeouts":{"mcpOAuth":{"cleaup":1}}}`, "unknown field"},
	} {
		path := filepath.Join(t.TempDir(), "settings.json")
		if err := os.WriteFile(path, []byte(tc.json), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadSettings(path, "", false); err == nil || !strings.Contains(err.Error(), tc.key) {
			t.Errorf("invalid policy %s returned %v, want error containing %q", tc.json, err, tc.key)
		}
	}
}
