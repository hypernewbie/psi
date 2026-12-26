package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/shellutil"
)

func writeTestFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConfigMergePartialOverride(t *testing.T) {
	dir := t.TempDir()
	user := writeTestFile(t, dir, "mcp.json", `{
		"mcpServers": {
			"files": {
				"command": "node",
				"args": ["server.js"],
				"env": {"TOKEN": "user-token"},
				"enabled": true
			},
			"exposed": {"command": "node", "enabled": true}
		}
	}`)
	project := writeTestFile(t, dir, "project.json", `{
		"mcpServers": {
			"files": {"enabled": false, "exposure": "direct", "toolExposure": {"read_*": "hidden"}},
			"exposed": {"exposure": "direct"}
		}
	}`)
	cfg, err := LoadConfig(user, project, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 2 {
		t.Fatalf("servers = %d", len(cfg.Servers))
	}
	byName := map[string]Server{}
	for _, item := range cfg.Servers {
		byName[item.Name] = item
	}
	server := byName["files"]
	if server.Enabled {
		t.Error("partial override did not disable the server")
	}
	if server.Source != "user" || server.EnabledSource != "project" {
		t.Errorf("sources = source %q, enabled %q; want user/project", server.Source, server.EnabledSource)
	}
	if server.Command != "node" || server.Env["TOKEN"] != "user-token" {
		t.Errorf("partial override lost the user connection definition: %+v", server)
	}
	if server.EnvSource["TOKEN"] != "user" {
		t.Errorf("credential provenance = %q", server.EnvSource["TOKEN"])
	}
	if server.Exposure != ExposureDirect {
		t.Errorf("exposure = %q", server.Exposure)
	}
	if len(server.ToolRules) != 1 || server.ToolRules[0].Pattern != "read_*" {
		t.Errorf("tool rules = %+v", server.ToolRules)
	}
	exposed := byName["exposed"]
	if !exposed.Enabled || exposed.Source != "user" || exposed.EnabledSource != "user" {
		t.Errorf("exposure-only override changed scopes: %+v", exposed)
	}
	if exposed.Exposure != ExposureDirect {
		t.Errorf("exposure-only override exposure = %q", exposed.Exposure)
	}
}

func TestConfigProjectCommandRequiresOptIn(t *testing.T) {
	dir := t.TempDir()
	user := writeTestFile(t, dir, "mcp.json", `{"mcpServers": {}}`)
	project := writeTestFile(t, dir, "project.json", `{
		"mcpServers": {
			"remote": {"command": "node", "env": {"TOKEN": "!printf project-token"}}
		}
	}`)
	cfg, err := LoadConfig(user, project, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 1 || !cfg.Servers[0].ProjectCommand {
		t.Fatalf("project command provenance not recorded: %+v", cfg.Servers)
	}
	if _, err := Resolve(context.Background(), cfg.Servers[0], false); err == nil {
		t.Fatal("project command ran without the user opt-in")
	}
	resolved, err := Resolve(context.Background(), cfg.Servers[0], true)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Env["TOKEN"] != "project-token" {
		t.Errorf("resolved token = %q", resolved.Env["TOKEN"])
	}
}

func TestConfigDuplicateKeys(t *testing.T) {
	dir := t.TempDir()
	user := writeTestFile(t, dir, "mcp.json", `{"mcpServers": {"a": {"command": "x", "enabled": true, "enabled": false}}}`)
	cfg, err := LoadConfig(user, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 0 || len(cfg.Warnings) == 0 {
		t.Fatalf("duplicate entry field should fail only its entry: %+v", cfg)
	}

	writeTestFile(t, dir, "root.json", `{"mcpServers": {}, "mcpServers": {}}`)
	if _, err := LoadConfig(filepath.Join(dir, "root.json"), "", false); err == nil {
		t.Fatal("duplicate root key accepted")
	}

	writeTestFile(t, dir, "names.json", `{"mcpServers": {"a": {"command": "x"}, "a": {"command": "y"}}}`)
	if _, err := LoadConfig(filepath.Join(dir, "names.json"), "", false); err == nil {
		t.Fatal("duplicate server name accepted")
	}

	writeTestFile(t, dir, "siblings.json", `{"mcpServers": {
		"bad": {"command": "x", "env": {"A": "1", "A": "2"}},
		"good": {"command": "node"}
	}}`)
	cfg, err = LoadConfig(filepath.Join(dir, "siblings.json"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Name != "good" {
		t.Fatalf("sibling recovery failed: %+v", cfg)
	}
}

func TestConfigNullAndCollision(t *testing.T) {
	dir := t.TempDir()
	user := writeTestFile(t, dir, "mcp.json", `{"mcpServers": {
		"nullfield": {"command": "x", "enabled": null},
		"a-b": {"command": "x"},
		"a_b": {"command": "y"}
	}}`)
	cfg, err := LoadConfig(user, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Name != "a-b" {
		t.Fatalf("collision/null handling = %+v", cfg.Servers)
	}
	if len(cfg.Warnings) < 2 {
		t.Errorf("warnings = %v", cfg.Warnings)
	}
}

func TestConfigExposureOrder(t *testing.T) {
	server := Server{Exposure: ExposureCodemode, ToolRules: []ExposureRule{
		{Pattern: "read_*", Exposure: ExposureHidden},
		{Pattern: "*", Exposure: ExposureDirect},
		{Pattern: "read_file", Exposure: ExposureDeferred},
	}}
	if got := effectiveExposure(server, "read_file"); got != ExposureDeferred {
		t.Errorf("exact match = %q", got)
	}
	if got := effectiveExposure(server, "read_dir"); got != ExposureHidden {
		t.Errorf("first wildcard = %q", got)
	}
	if got := effectiveExposure(server, "write_file"); got != ExposureDirect {
		t.Errorf("fallback wildcard = %q", got)
	}
	server.ToolRules = server.ToolRules[:1]
	if got := effectiveExposure(server, "other"); got != ExposureCodemode {
		t.Errorf("server default = %q", got)
	}
}

func TestConfigRootShapes(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "absent.json", `{}`)
	cfg, err := LoadConfig(filepath.Join(dir, "absent.json"), "", false)
	if err != nil || len(cfg.Servers) != 0 {
		t.Fatalf("absent mcpServers: %+v, %v", cfg, err)
	}
	writeTestFile(t, dir, "null.json", `{"mcpServers": null}`)
	if _, err := LoadConfig(filepath.Join(dir, "null.json"), "", false); err == nil {
		t.Fatal("null mcpServers accepted")
	}
	writeTestFile(t, dir, "array.json", `{"mcpServers": []}`)
	if _, err := LoadConfig(filepath.Join(dir, "array.json"), "", false); err == nil {
		t.Fatal("array mcpServers accepted")
	}
}

func TestConfigProjectNotReadWithoutTrust(t *testing.T) {
	dir := t.TempDir()
	user := writeTestFile(t, dir, "mcp.json", `{"mcpServers": {}}`)
	project := writeTestFile(t, dir, "project.json", `not json at all`)
	cfg, err := LoadConfig(user, project, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 0 {
		t.Fatalf("untrusted project servers loaded: %+v", cfg.Servers)
	}
}

func TestConfigDisabledDoesNotResolve(t *testing.T) {
	dir := t.TempDir()
	user := writeTestFile(t, dir, "mcp.json", `{"mcpServers": {
		"off": {"command": "x", "enabled": false, "env": {"TOKEN": "!printf nope"}}
	}}`)
	cfg, err := LoadConfig(user, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Enabled {
		t.Fatalf("disabled entry was not retained: %+v", cfg.Servers)
	}
	if !reflect.DeepEqual(cfg.Servers[0].Env, map[string]string{"TOKEN": "!printf nope"}) {
		t.Errorf("disabled entry was interpolated at load: %+v", cfg.Servers[0].Env)
	}
}

func TestConfigTimeoutBounds(t *testing.T) {
	dir := t.TempDir()
	for _, value := range []string{"0", "-1", "1e300"} {
		user := writeTestFile(t, dir, "mcp-"+strings.ReplaceAll(value, "-", "neg")+".json", `{"mcpServers":{"bad":{"command":"x","timeout":`+value+`},"good":{"command":"node"}}}`)
		cfg, err := LoadConfig(user, "", false)
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Servers) != 1 || cfg.Servers[0].Name != "good" {
			t.Fatalf("timeout %s did not fail only its entry: %+v", value, cfg.Servers)
		}
	}
}

func TestConfigRejectsTrailingData(t *testing.T) {
	dir := t.TempDir()
	bad := writeTestFile(t, dir, "bad.json", `{"mcpServers": {}} garbage`)
	if _, err := LoadConfig(bad, "", false); err == nil {
		t.Fatal("trailing JSON data was accepted")
	}
	good := writeTestFile(t, dir, "good.json", "{\"mcpServers\": {}}\n\t")
	if _, err := LoadConfig(good, "", false); err != nil {
		t.Fatalf("trailing whitespace was rejected: %v", err)
	}
}

func TestConfigRejectsUnsendableHTTPHeaders(t *testing.T) {
	for _, tt := range []struct {
		name  string
		value string
	}{
		{"CRLF", "a\r\nb"},
		{"vertical tab", "a\vb"},
		{"DEL", "a\x7fb"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			value, err := json.Marshal(tt.value)
			if err != nil {
				t.Fatal(err)
			}
			path := writeTestFile(t, t.TempDir(), "headers.json", `{"mcpServers": {
				"literal": {"url": "https://example.invalid/mcp", "headers": {"X-Test": `+string(value)+`}},
				"interpolated": {"url": "https://example.invalid/mcp", "headers": {"X-Test": "${MCP_HEADER_VALUE}"}}
			}}`)
			cfg, err := LoadConfig(path, "", false)
			if err != nil {
				t.Fatal(err)
			}
			if names := cfg.SortedNames(); !reflect.DeepEqual(names, []string{"interpolated"}) {
				t.Fatalf("server names = %v, want only interpolated", names)
			}
			t.Setenv("MCP_HEADER_VALUE", tt.value)
			if _, err := Resolve(t.Context(), cfg.Servers[0], false); ErrorClass(err) != "config" {
				t.Fatalf("resolving invalid header returned %v, want config error", err)
			}
			t.Setenv("MCP_HEADER_VALUE", "a\tb")
			if _, err := Resolve(t.Context(), cfg.Servers[0], false); err != nil {
				t.Fatalf("legal horizontal tab was rejected: %v", err)
			}
		})
	}
}

func TestConfigRejectsCaseInsensitiveDuplicateHeaders(t *testing.T) {
	path := writeTestFile(t, t.TempDir(), "mcp.json", `{"mcpServers": {
		"duplicate": {"url": "https://example.invalid/mcp", "headers": {"X-Example": "1", "x-example": "2"}},
		"distinct": {"url": "https://example.invalid/mcp", "headers": {"X-Example": "1", "x-other": "2"}}
	}}`)
	cfg, err := LoadConfig(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if names := cfg.SortedNames(); !reflect.DeepEqual(names, []string{"distinct"}) {
		t.Fatalf("server names = %v, want only distinct", names)
	}
}

func TestConfigRequiresUsableHTTPEndpointAuthority(t *testing.T) {
	path := writeTestFile(t, t.TempDir(), "mcp.json", `{"mcpServers": {
		"missing_host": {"url": "http://:8080/mcp"},
		"port_zero": {"url": "http://example.invalid:0/mcp"},
		"port_overflow": {"url": "http://example.invalid:65536/mcp"},
		"valid_ipv6": {"url": "http://[::1]:65535/mcp"}
	}}`)
	cfg, err := LoadConfig(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if names := cfg.SortedNames(); !reflect.DeepEqual(names, []string{"valid_ipv6"}) {
		t.Fatalf("server names = %v, want only valid_ipv6", names)
	}
}

func TestInterpolationCancellationDuringFailedResolution(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	output, err := runInterpolationCommandWith(ctx, "unused", interpolationOptions{
		resolveShell: func() (shellutil.Config, error) {
			cancel()
			return shellutil.Config{}, os.ErrNotExist
		},
	})
	if output != "" || !errors.Is(err, context.Canceled) || ErrorClass(err) != "cancelled" {
		t.Fatalf("cancelled interpolation = %q, %v (class %q)", output, err, ErrorClass(err))
	}
}

func TestResolveDoesNotStartPreCancelledCommand(t *testing.T) {
	// If cancellation is checked before launch, shell lookup cannot mask it.
	t.Setenv("PSI_SHELL", filepath.Join(t.TempDir(), "missing-shell"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	server := Server{Env: map[string]string{"TOKEN": "!printf token"}}
	if _, err := Resolve(ctx, server, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("Resolve returned %v, want context.Canceled", err)
	}
}
