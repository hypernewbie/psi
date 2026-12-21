package mcp

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func detailTestTool(server, raw string, exposure Exposure) Tool {
	return Tool{
		Name:     "mcp__" + server + "__" + raw,
		RawName:  raw,
		Server:   server,
		Epoch:    1,
		Exposure: exposure,
	}
}

func TestMCPServerDetailBoundsAndRemainder(t *testing.T) {
	manager := NewManager(Options{})
	t.Cleanup(manager.Stop)
	catalog := make([]Tool, 105)
	for i := range catalog {
		raw := fmt.Sprintf("t%03d", i)
		catalog[i] = Tool{Name: "mcp__bulk__" + raw, RawName: raw, Server: "bulk", Epoch: 1, Exposure: ExposureDirect}
	}
	manager.mu.Lock()
	manager.servers["bulk"] = &serverState{
		cfg:     Server{Name: "bulk", Enabled: true, Transport: TransportHTTP, Source: "user", Exposure: ExposureDirect},
		status:  serverStateReady,
		epoch:   1,
		catalog: catalog,
	}
	manager.order = []string{"bulk"}
	manager.publishLocked()
	manager.mu.Unlock()

	snapshot := manager.Snapshot()
	if len(snapshot.Servers) != 1 {
		t.Fatalf("servers = %+v", snapshot.Servers)
	}
	status := snapshot.Servers[0]
	if status.Discovered != 105 || status.Exposed != 105 || status.Deferred != 0 || status.Hidden != 0 || status.ErrorClass != "" {
		t.Fatalf("bulk counts = %+v", status)
	}
	detail, ok := manager.ServerDetail("bulk")
	if !ok {
		t.Fatal("ServerDetail refused a published server")
	}
	if detail.Status.Discovered != 105 || detail.Status.Exposed != 105 {
		t.Fatalf("detail status = %+v", detail.Status)
	}
	if len(detail.Tools) != 100 {
		t.Fatalf("detail tools = %d, want 100", len(detail.Tools))
	}
	if detail.Tools[0].Name != "t000" || detail.Tools[99].Name != "t099" {
		t.Fatalf("detail tool order = first %q last %q", detail.Tools[0].Name, detail.Tools[99].Name)
	}
	if detail.Tools[0].Exposure != ExposureDirect || detail.Remaining != 5 {
		t.Fatalf("detail exposure/remainder = %+v remaining=%d", detail.Tools[0], detail.Remaining)
	}
	if _, ok := manager.ServerDetail("missing"); ok {
		t.Fatal("ServerDetail accepted an unknown server")
	}
}

func TestMCPServerDetailMixedCountsAndCollision(t *testing.T) {
	manager := NewManager(Options{})
	t.Cleanup(manager.Stop)
	aCatalog := []Tool{
		{Name: "mcp__shared", RawName: "shared", Server: "a", Epoch: 1, Exposure: ExposureDirect},
		{Name: "mcp__a__unique", RawName: "unique", Server: "a", Epoch: 1, Exposure: ExposureDirect},
		{Name: "mcp__a__later", RawName: "later", Server: "a", Epoch: 1, Exposure: ExposureDeferred},
		{Name: "mcp__a__secret", RawName: "secret", Server: "a", Epoch: 1, Exposure: ExposureHidden},
	}
	bCatalog := []Tool{
		{Name: "mcp__shared", RawName: "shared", Server: "b", Epoch: 1, Exposure: ExposureDirect},
		{Name: "mcp__b__unique", RawName: "unique", Server: "b", Epoch: 1, Exposure: ExposureDirect},
	}
	manager.mu.Lock()
	manager.servers["a"] = &serverState{
		cfg:     Server{Name: "a", Enabled: true, Transport: TransportHTTP, Source: "user", Exposure: ExposureDirect},
		status:  serverStateReady,
		epoch:   1,
		catalog: aCatalog,
	}
	manager.servers["b"] = &serverState{
		cfg:     Server{Name: "b", Enabled: true, Transport: TransportHTTP, Source: "user", Exposure: ExposureDirect},
		status:  serverStateReady,
		epoch:   1,
		catalog: bCatalog,
	}
	manager.order = []string{"a", "b"}
	manager.publishLocked()
	manager.mu.Unlock()

	snapshot := manager.Snapshot()
	statusA, ok := func() (ServerStatus, bool) {
		for _, status := range snapshot.Servers {
			if status.Name == "a" {
				return status, true
			}
		}
		return ServerStatus{}, false
	}()
	if !ok {
		t.Fatal("server a missing from snapshot")
	}
	if statusA.Discovered != 4 || statusA.Exposed != 1 || statusA.Deferred != 1 || statusA.Hidden != 1 || statusA.ErrorClass != "tool-name-collision" {
		t.Fatalf("mixed counts = %+v, want 4 discovered/1 exposed/1 deferred/1 hidden/collision", statusA)
	}
	statusB, ok := func() (ServerStatus, bool) {
		for _, status := range snapshot.Servers {
			if status.Name == "b" {
				return status, true
			}
		}
		return ServerStatus{}, false
	}()
	if !ok {
		t.Fatal("server b missing from snapshot")
	}
	if statusB.Discovered != 2 || statusB.Exposed != 1 || statusB.Deferred != 0 || statusB.Hidden != 0 || statusB.ErrorClass != "tool-name-collision" {
		t.Fatalf("collision sibling counts = %+v", statusB)
	}
	if _, ok := snapshot.Find("mcp__shared"); ok {
		t.Fatal("colliding route stayed published")
	}
	for _, want := range []string{"mcp__a__unique", "mcp__b__unique"} {
		if _, ok := snapshot.Find(want); !ok {
			t.Fatalf("unambiguous route %q missing", want)
		}
	}
	detail, ok := manager.ServerDetail("a")
	if !ok {
		t.Fatal("ServerDetail refused mixed server")
	}
	if len(detail.Tools) != 4 || detail.Remaining != 0 {
		t.Fatalf("detail tools=%d remaining=%d", len(detail.Tools), detail.Remaining)
	}
	wantNames := []string{"shared", "unique", "later", "secret"}
	wantExposures := []Exposure{ExposureDirect, ExposureDirect, ExposureDeferred, ExposureHidden}
	for i, tool := range detail.Tools {
		if tool.Name != wantNames[i] || tool.Exposure != wantExposures[i] {
			t.Fatalf("detail tool %d = %+v, want %q/%q", i, tool, wantNames[i], wantExposures[i])
		}
	}
}

func TestMCPStatusSafeDetailAndReloadDetail(t *testing.T) {
	const safeMessage = "input schema must be a JSON object"
	if got := safeMCPConfigDetail(configErr("schema", safeMessage)); got != safeMessage {
		t.Fatalf("allowlisted detail = %q", got)
	}
	if got := safeMCPConfigDetail(fmt.Errorf("tool PRIVATE_TOOL_CANARY: %w", configErr("schema", safeMessage))); got != safeMessage {
		t.Fatalf("wrapped allowlisted detail = %q", got)
	}
	if got := safeMCPConfigDetail(configErr("config", "header X-Private-Header-Name is invalid: PRIVATE_CANARY")); got != "" {
		t.Fatalf("unsafe config message leaked detail %q", got)
	}
	if got := safeMCPConfigDetail(errors.New("PRIVATE_CANARY")); got != "" {
		t.Fatalf("plain error leaked detail %q", got)
	}

	const longMessage = "界" // placeholder for a multibyte exact message
	message := longMessage + strings.Repeat("界", 100)
	safeMCPConfigMessages[message] = true
	defer delete(safeMCPConfigMessages, message)
	capped := safeMCPConfigDetail(&ConfigError{Class: "config", Message: message})
	if len(capped) > maxMCPConfigDetailBytes || !utf8.ValidString(capped) {
		t.Fatalf("capped detail len=%d valid=%v", len(capped), utf8.ValidString(capped))
	}
	if len(capped) == 0 || len(capped) > maxMCPConfigDetailBytes || strings.ContainsRune(capped, utf8.RuneError) {
		t.Fatalf("capped detail boundary = %q", capped)
	}

	manager := NewManager(Options{})
	t.Cleanup(manager.Stop)
	state := &serverState{
		cfg:         Server{Name: "target", Enabled: true, Transport: TransportHTTP, Timeout: time.Second, Exposure: ExposureDirect, Source: "user"},
		status:      serverStateConnecting,
		epoch:       1,
		setupActive: true,
	}
	manager.mu.Lock()
	manager.servers["target"] = state
	manager.order = []string{"target"}
	manager.publishLocked()
	manager.mu.Unlock()
	manager.setupFailed(state, 1, configErr("schema", safeMessage))
	status := manager.Snapshot().Servers[0]
	if status.State != serverStateFailed || status.ErrorClass != "schema" || status.ErrorDetail != safeMessage {
		t.Fatalf("safe setup failure = %+v", status)
	}
	manager.mu.Lock()
	state.epoch = manager.nextEpochLocked()
	state.status = serverStateConnecting
	manager.mu.Unlock()
	manager.setupFailed(state, state.epoch, configErr("config", "header X-Private-Header-Name failed PRIVATE_CANARY"))
	status = manager.Snapshot().Servers[0]
	if status.ErrorClass != "config" || status.ErrorDetail != "" {
		t.Fatalf("unsafe setup failure = %+v, want class config with empty detail", status)
	}

	dir := t.TempDir()
	malformed := writeTestFile(t, dir, "bad.json", `null`)
	reloadManager := NewManager(Options{})
	t.Cleanup(reloadManager.Stop)
	input := Input{UserPath: malformed, Cwd: dir}
	reloadManager.Reload(input)
	reloadManager.applyReload(dequeueManagementTestReload(t, reloadManager))
	snapshot := reloadManager.Snapshot()
	if snapshot.ReloadError != "json" || snapshot.ReloadDetail != "mcp.json root must be an object" {
		t.Fatalf("reload detail = class %q detail %q", snapshot.ReloadError, snapshot.ReloadDetail)
	}
	empty := writeTestFile(t, dir, "empty.json", `{"mcpServers":{}}`)
	input.UserPath = empty
	reloadManager.Reload(input)
	reloadManager.applyReload(dequeueManagementTestReload(t, reloadManager))
	snapshot = reloadManager.Snapshot()
	if snapshot.ReloadError != "" || snapshot.ReloadDetail != "" || len(snapshot.Servers) != 0 {
		t.Fatalf("recovered reload = %+v", snapshot)
	}

	badEntry := writeTestFile(t, dir, "bad-entry.json", `{"mcpServers":{"bad":{"type":"http","url":"https://example.invalid/mcp","headers":{"X-Private-Header":"bad\u000bvalue"},"timeout":5}}}`)
	input.UserPath = badEntry
	reloadManager.Reload(input)
	reloadManager.applyReload(dequeueManagementTestReload(t, reloadManager))
	snapshot = reloadManager.Snapshot()
	if len(snapshot.Servers) != 0 || len(snapshot.Warnings) != 1 {
		t.Fatalf("zero-row warning snapshot = %+v", snapshot)
	}
	warning := snapshot.Warnings[0]
	if !strings.Contains(warning, `mcp server "bad"`) || !strings.Contains(warning, "header contains an invalid value") {
		t.Fatalf("safe warning = %q", warning)
	}
	if strings.Contains(warning, "X-Private-Header") || strings.Contains(warning, "PRIVATE") {
		t.Fatalf("warning leaked private header: %q", warning)
	}
}
