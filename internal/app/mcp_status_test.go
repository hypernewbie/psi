package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hypernewbie/psi/internal/mcp"
)

func TestMCPStatusReasonTable(t *testing.T) {
	base := mcp.ServerStatus{Name: "s", Transport: "http", State: "ready", Source: "user", ConfigEnabled: true, Discovered: 1, Exposed: 1}
	configOff := base
	configOff.ConfigEnabled = false
	configOff.EnabledSource = "project"
	configOff.ProjectDisabled = true
	configOff.State = "disabled"
	if got := mcpServerReason("en", configOff); got != "disabled in the project mcp.json" {
		t.Fatalf("config-off reason = %q", got)
	}
	configOff.EnabledSource = ""
	if got := mcpServerReason("en", configOff); got != "disabled in the unknown mcp.json" {
		t.Fatalf("unknown enabled scope reason = %q", got)
	}
	projectOff := base
	projectOff.ProjectDisabled = true
	projectOff.State = "disabled"
	if got := mcpServerReason("en", projectOff); got != "disabled for this project" {
		t.Fatalf("project-off reason = %q", got)
	}
	for _, state := range []string{"connecting", "reconnecting"} {
		status := base
		status.State = state
		if got := mcpServerReason("en", status); got != "setup in progress" {
			t.Fatalf("%s reason = %q", state, got)
		}
	}
	collision := base
	collision.ErrorClass = "tool-name-collision"
	if got := mcpServerReason("en", collision); !strings.Contains(got, "collide") {
		t.Fatalf("collision reason = %q", got)
	}
	zeroTools := base
	zeroTools.Discovered = 0
	zeroTools.Exposed = 0
	if got := mcpServerReason("en", zeroTools); got != "connected; the server reports no tools" {
		t.Fatalf("zero-tools reason = %q", got)
	}
	hiddenOnly := base
	hiddenOnly.Discovered = 3
	hiddenOnly.Exposed = 0
	hiddenOnly.Deferred = 1
	hiddenOnly.Hidden = 2
	if got := mcpServerReason("en", hiddenOnly); got != "all tools are withheld by exposure rules" {
		t.Fatalf("policy-only reason = %q", got)
	}
	exposed := base
	exposed.Discovered = 3
	exposed.Exposed = 1
	exposed.Deferred = 1
	exposed.Hidden = 1
	if got := mcpServerReason("en", exposed); got != "" {
		t.Fatalf("ready exposed reason = %q, want empty", got)
	}
	for _, class := range []string{
		"permission", "auth", "certificate", "timeout", "cancelled", "missing-env",
		"config", "json", "io", "command", "limit", "catalog", "schema", "listener",
		"connection", "session-lost", "rate-limit", "server", "unsupported",
	} {
		status := base
		status.State = "failed"
		status.ErrorClass = class
		got := mcpServerReason("en", status)
		if got == "" || got == "setup failed" {
			t.Fatalf("class %q reason = %q, want specific explanation", class, got)
		}
	}
	fallback := base
	fallback.State = "failed"
	fallback.ErrorClass = "unknown-class"
	if got := mcpServerReason("en", fallback); got != "setup failed" {
		t.Fatalf("unknown class reason = %q, want setup failed", got)
	}

	detail := mcp.ServerDetail{Status: mcp.ServerStatus{
		Name: "s", State: "ready", Source: "user", EnabledSource: "project", ConfigEnabled: true, ProjectDisabled: true,
		Discovered: 3, Exposed: 1, Deferred: 1, Hidden: 1, ErrorDetail: "input schema must be a JSON object",
		RefreshWarning: "timeout", NotificationsUnavailable: true,
	}}
	lines := strings.Join(mcpServerDetailLines("en", detail), "\n")
	for _, want := range []string{
		"definition: user mcp.json", "enabled: yes · enabled key: project", "project preference: disabled",
		"tools: 3 discovered · 1 exposed · 1 deferred · 1 hidden",
		"detail: input schema must be a JSON object", "refresh: failed (timeout)", "notifications: listener unavailable",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("detail lines missing %q: %q", want, lines)
		}
	}
	r := &runtime{}
	r.options.Language = "zh"
	picker, actions := r.mcpActionPicker(detail)
	if picker.Title != "MCP 服务器 s" || len(actions) == 0 || actions[0] != "enable" || picker.Options[0].Label != "在此项目中启用" {
		t.Fatalf("Chinese picker changed the server or its action: %+v, %v", picker, actions)
	}
	for _, want := range []string{"定义：user mcp.json", "项目偏好：已禁用", "详情：input schema must be a JSON object", "刷新：失败（timeout）"} {
		if !strings.Contains(picker.Context, want) {
			t.Errorf("Chinese picker missing %q: %q", want, picker.Context)
		}
	}
}

func TestMCPStatusSafeMessagesWarningsAndRecovery(t *testing.T) {
	fixture := newMCPPanelHTTPFixture(t)
	healthy := fixture.Endpoint("/healthy")
	fixture.Endpoint("/recovered")
	badServer := sdk.NewServer(&sdk.Implementation{Name: "bad-schema-fixture", Version: "1"}, nil)
	badTool := &sdk.Tool{Name: "PRIVATE_TOOL_CANARY", Description: "canary", InputSchema: map[string]any{"type": "object"}}
	badServer.AddTool(badTool, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{}, nil
	})
	// AddTool requires a valid object schema; mutate the stored declaration so
	// the server advertises an invalid one to the client.
	badTool.InputSchema = "not-an-object"
	badHTTP := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return badServer }, nil))
	t.Cleanup(badHTTP.Close)

	r := testRuntime(t)
	t.Setenv("PI_CODING_AGENT_DIR", r.agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", r.agentDir)
	configPath := filepath.Join(r.agentDir, "mcp.json")
	config := `{"mcpServers":{` +
		fixture.ServerEntry("healthy", "/healthy") + `,` +
		`"bad-schema":{"type":"http","url":` + mcpDisabledJSONKey(t, badHTTP.URL) + `,"exposure":"direct","timeout":30},` +
		`"bad-header":{"type":"http","url":"https://example.invalid/mcp","headers":{"X-Private-Header":"bad\u000bvalue"},"timeout":30},` +
		`"bad-exposure":{"type":"http","url":"https://example.invalid/mcp","exposure":"PRIVATE_EXPOSURE_CANARY","timeout":30}` +
		`}}`
	writeAppFile(t, configPath, config)
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	healthy.WaitInitialize(t, 1)
	_, out, send, finish := startBumpREPL(t, r)
	screen := newMCPPanelScreen(out)

	send("/mcp\r")
	waitMCPPanelScreen(t, screen, "list with failure and warnings", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) &&
			strings.Contains(text, "healthy") &&
			strings.Contains(text, "bad-schema · failed") &&
			strings.Contains(text, "header contains an invalid value") &&
			strings.Contains(text, "unsupported exposure")
	})
	frame := screen.text()
	for _, forbidden := range []string{"X-Private-Header", "PRIVATE_EXPOSURE_CANARY", "PRIVATE_TOOL_CANARY"} {
		if strings.Contains(frame, forbidden) {
			t.Fatalf("list view leaked %q: %q", forbidden, frame)
		}
	}
	for _, want := range []string{`mcp server "bad-header"`, `mcp server "bad-exposure"`} {
		if !strings.Contains(frame, want) {
			t.Fatalf("list view missing warning label %q: %q", want, frame)
		}
	}

	send("\x1b[B")
	waitMCPPanelScreen(t, screen, "select bad-schema", func(text string) bool {
		line, ok := mcpPanelSelectedLine(text, "bad-schema")
		return ok && strings.Contains(line, "failed")
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "bad-schema action detail", func(text string) bool {
		return strings.Contains(text, "MCP server bad-schema") &&
			strings.Contains(text, "the server returned an invalid tool schema") &&
			strings.Contains(text, "detail: input schema must be a JSON object")
	})
	frame = screen.text()
	for _, forbidden := range []string{"X-Private-Header", "PRIVATE_EXPOSURE_CANARY", "PRIVATE_TOOL_CANARY"} {
		if strings.Contains(frame, forbidden) {
			t.Fatalf("action view leaked %q: %q", forbidden, frame)
		}
	}
	send("\x1b")
	waitMCPPanelScreen(t, screen, "back to list", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle)
	})
	send("\x1b")
	waitMCPPanelScreen(t, screen, "editor after list", func(string) bool {
		return semanticEditorReady(screen.model)
	})

	var statusOut bytes.Buffer
	r.printMCPStatus(&statusOut)
	statusText := statusOut.String()
	for _, want := range []string{
		`mcp server "bad-header": header contains an invalid value`,
		`mcp server "bad-exposure": unsupported exposure`,
		"bad-schema",
		"reason: the server returned an invalid tool schema",
		"detail: input schema must be a JSON object",
	} {
		if !strings.Contains(statusText, want) {
			t.Fatalf("text status missing %q: %q", want, statusText)
		}
	}
	for _, forbidden := range []string{"X-Private-Header", "PRIVATE_EXPOSURE_CANARY", "PRIVATE_TOOL_CANARY"} {
		if strings.Contains(statusText, forbidden) {
			t.Fatalf("text status leaked %q: %q", forbidden, statusText)
		}
	}

	updated := `{"mcpServers":{` +
		fixture.ServerEntry("healthy", "/healthy") + `,` +
		fixture.ServerEntry("bad-schema", "/recovered") + `}}`
	writeAppFile(t, configPath, updated)
	r.reloadMCP()
	send("/mcp\r")
	waitMCPPanelScreen(t, screen, "recovered list", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) && mcpPanelTextHasRow(text, "bad-schema · ready")
	})
	send("\x1b[B")
	waitMCPPanelScreen(t, screen, "select recovered server", func(text string) bool {
		_, ok := mcpPanelSelectedLine(text, "bad-schema")
		return ok
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "recovered action menu", func(text string) bool {
		if !strings.Contains(text, "MCP server bad-schema") || !mcpPanelSelectedOption(text, "Disable for this project") {
			return false
		}
		return strings.Contains(text, "Tools") && !strings.Contains(text, "invalid tool schema") && !strings.Contains(text, "detail:")
	})
	if frame := screen.text(); strings.Contains(frame, "header contains an invalid value") || strings.Contains(frame, "unsupported exposure") {
		t.Fatalf("recovered action view kept old warnings: %q", frame)
	}
	send("\x1b")
	waitMCPPanelScreen(t, screen, "recovered back to list", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle)
	})
	send("\x1b")
	waitMCPPanelScreen(t, screen, "editor after recovery", func(string) bool {
		return semanticEditorReady(screen.model)
	})
	statusOut.Reset()
	r.printMCPStatus(&statusOut)
	recoveredStatus := statusOut.String()
	if strings.Contains(recoveredStatus, "invalid tool schema") || strings.Contains(recoveredStatus, "detail:") ||
		strings.Contains(recoveredStatus, "header contains an invalid value") || strings.Contains(recoveredStatus, "bad-header") {
		t.Fatalf("recovered status kept old diagnostics: %q", recoveredStatus)
	}
	if !strings.Contains(recoveredStatus, "bad-schema") || !strings.Contains(recoveredStatus, "ready") {
		t.Fatalf("recovered status = %q", recoveredStatus)
	}
	send("/quit\r")
	finish()
}

func TestMCPStatusProjectPresenceAndZeroFallback(t *testing.T) {
	r := testRuntime(t)
	work := r.store.Cwd()
	writeAppFile(t, filepath.Join(work, ".pi", "mcp.json"), `{"mcpServers":{"PRIVATE_PROJECT_SERVER":{"command":"PRIVATE_COMMAND"}}}`)
	writeAppFile(t, filepath.Join(r.agentDir, "mcp.json"), `{"mcpServers":{}}`)
	writeAppFile(t, filepath.Join(r.agentDir, "mcp-disabled.json"), `{"mcpServers":`)
	startSettledMCP(t, r)
	if r.mcpPreferenceWarning != mcpPreferenceReadWarning {
		t.Fatalf("bad preference store did not retain the fixed warning: %q", r.mcpPreferenceWarning)
	}
	r.projectTrust = projectPromptSkipped

	var out bytes.Buffer
	r.printMCPStatus(&out)
	text := out.String()
	for _, want := range []string{
		"mcp: no servers configured",
		"not approved at startup",
		"approve the project and restart psi",
		"mcp: " + mcpPreferenceReadWarning,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("zero-server text fallback missing %q: %q", want, text)
		}
	}
	for _, forbidden := range []string{"PRIVATE_PROJECT_SERVER", "PRIVATE_COMMAND"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("zero-server text leaked %q: %q", forbidden, text)
		}
	}

	snapshot := &mcp.Snapshot{
		Revision:     9,
		ReloadError:  "json",
		ReloadDetail: "mcp.json root must be an object",
		Warnings:     []string{`mcp server "bad": header contains an invalid value`},
	}
	context := r.mcpListContext(snapshot, "", r.mcpProjectConfigPresent())
	if !strings.Contains(context, "not approved at startup") {
		t.Fatalf("list context missed skipped-project note: %q", context)
	}
	if !strings.Contains(context, "more diagnostics: use /mcp status") {
		t.Fatalf("list context did not bound notes: %q", context)
	}
	for _, forbidden := range []string{"PRIVATE_PROJECT_SERVER", "PRIVATE_COMMAND"} {
		if strings.Contains(context, forbidden) {
			t.Fatalf("list context leaked %q: %q", forbidden, context)
		}
	}
	notes := r.mcpGlobalNotes(snapshot, true)
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, "reload error (json): mcp.json root must be an object") {
		t.Fatalf("global notes missed reload detail: %q", joined)
	}

	r.projectTrust = projectUntrusted
	out.Reset()
	r.printMCPStatus(&out)
	denied := out.String()
	if !strings.Contains(denied, "not trusted in this session") || strings.Contains(denied, "not approved at startup") {
		t.Fatalf("denied project note = %q", denied)
	}
	if strings.Contains(denied, "PRIVATE_PROJECT_SERVER") {
		t.Fatalf("denied note leaked project fixture name: %q", denied)
	}

	noStore := &runtime{}
	var noStoreOut bytes.Buffer
	noStore.printMCPStatus(&noStoreOut)
	if !strings.Contains(noStoreOut.String(), "mcp: not started") {
		t.Fatalf("nil store status = %q", noStoreOut.String())
	}

	missing := testRuntime(t)
	missing.startMCP()
	missing.projectTrust = projectUntrusted
	t.Cleanup(func() {
		missing.stopMCP()
		missing.waitMCP(5 * time.Second)
	})
	var missingOut bytes.Buffer
	missing.printMCPStatus(&missingOut)
	if strings.Contains(missingOut.String(), ".pi/mcp.json is present") {
		t.Fatalf("missing project file produced a presence note: %q", missingOut.String())
	}
}

func TestMCPStatusProjectPresenceRefreshesOnReloadAction(t *testing.T) {
	r := testRuntime(t)
	t.Setenv("PI_CODING_AGENT_DIR", r.agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", r.agentDir)
	fixture := newMCPPanelHTTPFixture(t)
	endpoint := fixture.Endpoint("/alpha")
	writeAppFile(t, filepath.Join(r.agentDir, "mcp.json"), `{"mcpServers":{`+fixture.ServerEntry("alpha", "/alpha")+`}}`)
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	endpoint.WaitInitialize(t, 1)
	_, out, send, finish := startBumpREPL(t, r)
	screen := newMCPPanelScreen(out)
	send("/mcp\r")
	waitMCPPanelScreenSelected(t, screen, "list before creating project config", "alpha")
	if strings.Contains(screen.text(), ".pi/mcp.json is present") {
		t.Fatal("reported a project config before it existed")
	}
	writeAppFile(t, filepath.Join(r.store.Cwd(), ".pi", "mcp.json"), `{"mcpServers":{"PRIVATE_PROJECT_SERVER":{"command":"PRIVATE_PROJECT_COMMAND"}}}`)
	send("\x1b[B")
	waitMCPPanelScreenOptionSelected(t, screen, "reload action selected", "Reload configuration")
	send("\r")
	waitMCPPanelScreen(t, screen, "project presence note after reload", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) &&
			strings.Contains(text, ".pi/mcp.json is present") &&
			strings.Contains(text, "not trusted")
	})
	if frame := screen.text(); strings.Contains(frame, "PRIVATE_PROJECT_SERVER") || strings.Contains(frame, "PRIVATE_PROJECT_COMMAND") {
		t.Fatalf("reload presence note leaked project contents: %q", frame)
	}
	send("\x1b")
	waitMCPPanelScreenEditor(t, screen, "editor after reload presence")
	send("/quit\r")
	finish()
}

func TestMCPStatusLongNamesAndControls(t *testing.T) {
	if got := mcpToolDisplayName("en", "echo-1.tool_x"); got != "echo-1.tool_x" {
		t.Fatalf("valid tool display = %q", got)
	}
	if got := mcpToolDisplayName("en", strings.Repeat("a", 128)); got != strings.Repeat("a", 128) {
		t.Fatalf("128-byte tool display changed")
	}
	for _, bad := range []string{
		strings.Repeat("a", 129),
		"line\nbreak",
		"bad\x1b[31m",
		"",
		"space name",
	} {
		if got := mcpToolDisplayName("en", bad); got != "[invalid tool name]" {
			t.Fatalf("invalid tool display for %q = %q", bad, got)
		}
	}

	dir := t.TempDir()
	badName := "bad\nname\t\x1b[31m"
	badKey, err := jsonMarshalTestString(badName)
	if err != nil {
		t.Fatal(err)
	}
	path := writeTestFileAt(t, dir, "mcp.json", `{"mcpServers":{`+badKey+`:{"command":"x"},"ok":{"command":"x","enabled":false}}}`)
	cfg, err := mcp.LoadConfig(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Name != "ok" {
		t.Fatalf("invalid name added a server: %+v", cfg.Servers)
	}
	if len(cfg.Warnings) != 1 {
		t.Fatalf("warnings = %q", cfg.Warnings)
	}
	warning := cfg.Warnings[0]
	if strings.ContainsAny(warning, "\n\t\x1b") || strings.Contains(warning, "bad") {
		t.Fatalf("invalid name leaked into warning: %q", warning)
	}
	if !strings.Contains(warning, "mcp server entry") {
		t.Fatalf("warning lost fixed label: %q", warning)
	}

	r := &runtime{}
	snapshot := &mcp.Snapshot{Revision: 1, Servers: []mcp.ServerStatus{{
		Name: "evil\nname\x1b[2J", Transport: "http", State: "ready", Source: "user\nproject",
		EnabledSource: "user\x1b[31m", ConfigEnabled: true, Discovered: 1, Exposed: 1,
	}}}
	picker, choices := r.mcpListPicker(snapshot, "", "", 0, "", false)
	if len(choices) != 3 || len(picker.Options) != 3 {
		t.Fatalf("multiline name changed list choices: choices=%d options=%d", len(choices), len(picker.Options))
	}
	if choices[0].name != "evil\nname\x1b[2J" || choices[0].action != "" {
		t.Fatalf("server choice key changed: %+v", choices[0])
	}
	for _, value := range []string{picker.Options[0].Label, picker.Options[0].Description} {
		if strings.ContainsAny(value, "\n\x1b") {
			t.Fatalf("list option kept control characters: %q", value)
		}
	}
	for _, line := range strings.Split(picker.Context, "\n") {
		if strings.ContainsAny(line, "\x1b") || strings.Contains(line, "evil") {
			t.Fatalf("snapshot name leaked into context as a separate line: %q", picker.Context)
		}
	}
}

func jsonMarshalTestString(value string) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func writeTestFileAt(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
