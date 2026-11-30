package pibridge

import (
	"os"
	"testing"
)

func TestParseEndpoint(t *testing.T) {
	pipe := `unix:\\.\pipe\phi-pi-0123456789abcdef0123456789abcdef`
	tests := []struct {
		name    string
		target  string
		network string
		addr    string
		ok      bool
	}{
		{"socket", "unix:/tmp/bridge.sock", "unix", "/tmp/bridge.sock", true},
		{"pipe", pipe, "pipe", `\\.\pipe\phi-pi-0123456789abcdef0123456789abcdef`, true},
		{"empty", "", "", "", false},
		{"bare scheme", "unix:", "", "", false},
		{"tcp disguised as unix", "unix:localhost:1234", "", "", false},
		{"other namespace pipe", `unix:\\.\pipe\other-thing`, "", "", false},
		{"remote pipe host", `unix:\\server\pipe\phi-pi-abc`, "", "", false},
		{"npipe scheme", `npipe://./pipe/phi-pi-abc`, "", "", false},
		{"dns target", "dns:example.com:443", "", "", false},
		{"relative path", "unix:relative.sock", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			network, addr, ok := parseEndpoint(tt.target)
			if ok != tt.ok || network != tt.network || addr != tt.addr {
				t.Fatalf("parseEndpoint(%q) = (%q, %q, %v), want (%q, %q, %v)",
					tt.target, network, addr, ok, tt.network, tt.addr, tt.ok)
			}
		})
	}
}

func TestFromEnvAcceptsPipeForm(t *testing.T) {
	target := `unix:\\.\pipe\phi-pi-0123456789abcdef0123456789abcdef`
	t.Setenv(envEndpoint, target)
	t.Setenv(envPaneID, "pane-1")
	t.Setenv(envProcessID, "proc-1")
	t.Setenv(envToken, "secret-token")
	c := FromEnv(Snapshot{Generation: 1, SessionID: "s1"})
	if c == nil {
		t.Fatal("pipe endpoint produced no client")
	}
	if c.endpoint != target {
		t.Fatalf("endpoint = %q, want %q", c.endpoint, target)
	}
	for _, key := range []string{envEndpoint, envPaneID, envProcessID, envToken, envAttachmentRoot} {
		if got := os.Getenv(key); got != "" {
			t.Errorf("%s not cleared: %q", key, got)
		}
	}
}

func TestFromEnvRejectsNonLocalTargets(t *testing.T) {
	for _, target := range []string{
		`unix:\\.\pipe\other-thing`,
		`unix:\\server\pipe\phi-pi-abc`,
		"unix:localhost:1234",
		"dns:example.com:443",
	} {
		t.Setenv(envEndpoint, target)
		t.Setenv(envPaneID, "p")
		t.Setenv(envProcessID, "q")
		t.Setenv(envToken, "secret")
		if c := FromEnv(Snapshot{}); c != nil {
			t.Fatalf("target %q produced a client", target)
		}
	}
}
