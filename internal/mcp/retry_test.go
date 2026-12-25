package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hypernewbie/psi/internal/tools"
)

type retryFixture struct {
	server *httptest.Server
	mu     sync.Mutex
	paths  map[string]*retryEndpoint
}

type retryEndpoint struct {
	handler http.Handler

	mu           sync.Mutex
	failStatuses []int
	holdArmed    bool
	holdUsed     bool
	holdReached  chan struct{}
	holdRelease  chan struct{}
	releaseOnce  sync.Once

	initializeAttempts  atomic.Int64
	initializeCancelled atomic.Int64
	initEvents          chan int64
	cancelEvents        chan int64
}

func newRetryFixture(t *testing.T) *retryFixture {
	t.Helper()
	fixture := &retryFixture{paths: map[string]*retryEndpoint{}}
	fixture.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.mu.Lock()
		endpoint := fixture.paths[r.URL.Path]
		fixture.mu.Unlock()
		if endpoint == nil {
			http.NotFound(w, r)
			return
		}
		endpoint.serveHTTP(w, r)
	}))
	t.Cleanup(fixture.server.Close)
	return fixture
}

func (f *retryFixture) Add(path string) *retryEndpoint {
	server := sdk.NewServer(&sdk.Implementation{Name: "retry-fixture" + strings.ReplaceAll(path, "/", "-"), Version: "1"}, nil)
	server.AddTool(&sdk.Tool{
		Name:        "echo",
		Description: "Echo text",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}},
	}, func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var args struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: args.Text}}}, nil
	})
	endpoint := &retryEndpoint{
		handler:      sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil),
		initEvents:   make(chan int64, 64),
		cancelEvents: make(chan int64, 64),
	}
	f.mu.Lock()
	f.paths[path] = endpoint
	f.mu.Unlock()
	return endpoint
}

func (f *retryFixture) URL(path string) string { return f.server.URL + path }

func (f *retryFixture) InitializeCount(path string) int64 {
	f.mu.Lock()
	endpoint := f.paths[path]
	f.mu.Unlock()
	if endpoint == nil {
		return 0
	}
	return endpoint.initializeAttempts.Load()
}

func signalRetryEvent(channel chan int64, value int64) {
	select {
	case channel <- value:
	default:
	}
}

func (e *retryEndpoint) QueueInitializeStatus(statuses ...int) {
	e.mu.Lock()
	e.failStatuses = append(e.failStatuses, statuses...)
	e.mu.Unlock()
}

func (e *retryEndpoint) nextInitializeStatus() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.failStatuses) == 0 {
		return 0
	}
	status := e.failStatuses[0]
	e.failStatuses = e.failStatuses[1:]
	return status
}

func (e *retryEndpoint) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && rpcMethod(r) == "initialize" {
		signalRetryEvent(e.initEvents, e.initializeAttempts.Add(1))
		if status := e.nextInitializeStatus(); status != 0 {
			w.WriteHeader(status)
			return
		}
		if reached, release, held := e.claimHold(); held {
			close(reached)
			select {
			case <-release:
			case <-r.Context().Done():
				signalRetryEvent(e.cancelEvents, e.initializeCancelled.Add(1))
				return
			}
		}
	}
	e.handler.ServeHTTP(w, r)
}

func (e *retryEndpoint) claimHold() (chan struct{}, chan struct{}, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.holdArmed || e.holdUsed {
		return nil, nil, false
	}
	e.holdUsed = true
	return e.holdReached, e.holdRelease, true
}

func (e *retryEndpoint) HoldNextInitialize(t *testing.T) {
	t.Helper()
	e.mu.Lock()
	e.holdArmed = true
	e.holdReached = make(chan struct{})
	e.holdRelease = make(chan struct{})
	e.mu.Unlock()
	t.Cleanup(e.ReleaseInitializeGate)
}

func (e *retryEndpoint) ReleaseInitializeGate() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.holdRelease == nil {
		return
	}
	e.releaseOnce.Do(func() { close(e.holdRelease) })
}

func (e *retryEndpoint) WaitInitializeHeld(t *testing.T) {
	t.Helper()
	e.mu.Lock()
	reached := e.holdReached
	e.mu.Unlock()
	if reached == nil {
		t.Fatal("no initialize gate was armed")
	}
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	select {
	case <-reached:
	case <-timer.C:
		t.Fatal("timeout waiting for held initialize")
	}
}

func waitRetryEvent(t *testing.T, what string, events <-chan int64, current func() int64, want int64) {
	t.Helper()
	if current() >= want {
		return
	}
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		select {
		case got := <-events:
			if got >= want || current() >= want {
				return
			}
		case <-timer.C:
			t.Fatalf("timeout waiting for %s (have %d, want %d)", what, current(), want)
		}
	}
}

func (e *retryEndpoint) WaitInitializeAttempts(t *testing.T, want int64) {
	t.Helper()
	waitRetryEvent(t, "initialize attempts", e.initEvents, e.initializeAttempts.Load, want)
}

func (e *retryEndpoint) WaitInitializeCancelled(t *testing.T, want int64) {
	t.Helper()
	waitRetryEvent(t, "cancelled initialize", e.cancelEvents, e.initializeCancelled.Load, want)
}

func findRetryStatus(t *testing.T, snapshot *Snapshot, name string) ServerStatus {
	t.Helper()
	if snapshot == nil {
		t.Fatal("nil snapshot")
	}
	for _, status := range snapshot.Servers {
		if status.Name == name {
			return status
		}
	}
	t.Fatalf("server %q missing from snapshot %+v", name, snapshot.Servers)
	return ServerStatus{}
}

func TestMCPRetryIsolation(t *testing.T) {
	dir := t.TempDir()
	fixture := newRetryFixture(t)
	targetEndpoint := fixture.Add("/target")
	fixture.Add("/sibling")
	targetEndpoint.QueueInitializeStatus(http.StatusForbidden)
	configPath := writeProjectDisabledConfigFile(t, dir,
		projectDisabledHTTPEntry("target", fixture.URL("/target")),
		projectDisabledHTTPEntry("sibling", fixture.URL("/sibling")))
	input := Input{UserPath: configPath, Cwd: dir, ReadAvailable: true}
	manager := NewManager(Options{Input: input})
	manager.Start()
	t.Cleanup(func() {
		manager.Stop()
		manager.Wait()
	})
	initial := awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		status := findOptionalStatus(snapshot, "target")
		_, siblingReady := snapshot.Find("mcp__sibling__echo")
		return siblingReady && status != nil && status.State == serverStateFailed && status.ErrorClass == "auth"
	})
	siblingTool, ok := initial.Find("mcp__sibling__echo")
	if !ok {
		t.Fatal("sibling route missing")
	}
	siblingEpoch := siblingTool.Epoch
	manager.mu.Lock()
	manager.servers["sibling"].reconnects = 2
	manager.mu.Unlock()
	if detail, ok := manager.ServerDetail("target"); !ok || !detail.CanRetry {
		t.Fatalf("failed target detail = %+v ok=%v, want retryable", detail, ok)
	}
	targetEndpoint.HoldNextInitialize(t)

	if !manager.Retry("target", input) {
		t.Fatal("Retry refused an eligible failed target")
	}
	targetEndpoint.WaitInitializeHeld(t)
	snapshot := manager.Snapshot()
	targetStatus := findRetryStatus(t, snapshot, "target")
	if targetStatus.State != serverStateConnecting || targetStatus.ProjectDisabled || !targetStatus.ConfigEnabled {
		t.Fatalf("target while retry held = %+v", targetStatus)
	}
	if _, ok := snapshot.Find("mcp__target__echo"); ok {
		t.Fatal("target route published before held retry finished")
	}
	if result := manager.Call(context.Background(), siblingTool, tools.Invocation{Name: siblingTool.Name, Arguments: map[string]any{"text": "sibling-before"}}); result.IsError || len(result.Content) != 1 || result.Content[0].Text != "sibling-before" {
		t.Fatalf("sibling call while retry held = %+v", result)
	}
	snapshot = manager.Snapshot()
	if sibling, ok := snapshot.Find("mcp__sibling__echo"); !ok || sibling.Epoch != siblingEpoch {
		t.Fatalf("sibling route changed during retry: %+v ok=%v, want epoch %d", sibling, ok, siblingEpoch)
	}
	manager.mu.Lock()
	siblingReconnects := manager.servers["sibling"].reconnects
	manager.mu.Unlock()
	if siblingReconnects != 2 {
		t.Fatalf("sibling reconnect allowance after retry = %d, want 2", siblingReconnects)
	}
	if attempts := targetEndpoint.initializeAttempts.Load(); attempts != 2 {
		t.Fatalf("initialize attempts while held = %d, want 2", attempts)
	}

	if !manager.SetProjectDisabled("target", true) {
		t.Fatal("disable while retry held was refused")
	}
	targetEndpoint.WaitInitializeCancelled(t, 1)
	targetEndpoint.ReleaseInitializeGate()
	snapshot = manager.Snapshot()
	targetStatus = findRetryStatus(t, snapshot, "target")
	if targetStatus.State != serverStateDisabled || !targetStatus.ProjectDisabled {
		t.Fatalf("target after disable while held = %+v", targetStatus)
	}
	if _, ok := snapshot.Find("mcp__target__echo"); ok {
		t.Fatal("disabled target kept a route")
	}

	if !manager.SetProjectDisabled("target", false) {
		t.Fatal("enable after held retry was refused")
	}
	refreshed := awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		_, ok := snapshot.Find("mcp__target__echo")
		return ok
	})
	targetTool, ok := refreshed.Find("mcp__target__echo")
	if !ok {
		t.Fatal("enabled target route missing")
	}
	if result := manager.Call(context.Background(), targetTool, tools.Invocation{Name: targetTool.Name, Arguments: map[string]any{"text": "fresh-target"}}); result.IsError || len(result.Content) != 1 || result.Content[0].Text != "fresh-target" {
		t.Fatalf("fresh target call = %+v", result)
	}
	snapshot = manager.Snapshot()
	if sibling, ok := snapshot.Find("mcp__sibling__echo"); !ok || sibling.Epoch != siblingEpoch {
		t.Fatalf("sibling route after enable = %+v ok=%v, want epoch %d", sibling, ok, siblingEpoch)
	}
	manager.mu.Lock()
	siblingReconnects = manager.servers["sibling"].reconnects
	manager.mu.Unlock()
	if siblingReconnects != 2 {
		t.Fatalf("sibling reconnect allowance after enable = %d, want 2", siblingReconnects)
	}

	detail, ok := manager.ServerDetail("target")
	if !ok || detail.CanRetry {
		t.Fatalf("ready target detail = %+v ok=%v, want not retryable", detail, ok)
	}
	readyEpoch := detail.Epoch
	if manager.RetryFailed("target", readyEpoch, input) {
		t.Fatal("picker retry accepted a ready server")
	}
	afterRefusal, ok := manager.ServerDetail("target")
	if !ok || afterRefusal.Epoch != readyEpoch {
		t.Fatalf("picker retry refusal changed epoch: got %+v, want %d", afterRefusal, readyEpoch)
	}
	if tool, ok := manager.Snapshot().Find("mcp__target__echo"); !ok || tool.Epoch != targetTool.Epoch {
		t.Fatalf("picker retry refusal replaced the ready route: %+v ok=%v", tool, ok)
	}
	if attempts := targetEndpoint.initializeAttempts.Load(); attempts != 3 {
		t.Fatalf("initialize attempts after picker refusal = %d, want 3", attempts)
	}
}

func writeProjectDisabledConfigFile(t *testing.T, dir string, entries ...string) string {
	t.Helper()
	return writeTestFile(t, dir, "mcp.json", `{"mcpServers":{`+strings.Join(entries, ",")+`}}`)
}

func findOptionalStatus(snapshot *Snapshot, name string) *ServerStatus {
	if snapshot == nil {
		return nil
	}
	for i := range snapshot.Servers {
		if snapshot.Servers[i].Name == name {
			return &snapshot.Servers[i]
		}
	}
	return nil
}

func TestMCPRetryStale(t *testing.T) {
	t.Run("late publication", func(t *testing.T) {
		dir := t.TempDir()
		fixture := newRetryFixture(t)
		fixture.Add("/target")
		configPath := writeProjectDisabledConfigFile(t, dir, projectDisabledHTTPEntry("target", fixture.URL("/target")))
		input := Input{UserPath: configPath, Cwd: dir, ReadAvailable: true}
		manager := NewManager(Options{Input: input})
		t.Cleanup(func() {
			manager.Stop()
			manager.Wait()
		})
		for range cap(manager.setupSlot) {
			manager.setupSlot <- struct{}{}
		}
		manager.Reload(input)
		manager.applyReload(dequeueManagementTestReload(t, manager))
		manager.mu.Lock()
		state := manager.servers["target"]
		manager.mu.Unlock()
		if state == nil {
			t.Fatal("target state missing")
		}
		epoch := state.epoch
		_, conn, err := manager.connect(t.Context(), state, epoch, state.cfg, input, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !manager.SetProjectDisabled("target", true) {
			t.Fatal("disable was refused")
		}
		manager.publishConnection(t.Context(), state, epoch, conn)
		snapshot := manager.Snapshot()
		if _, ok := snapshot.Find("mcp__target__echo"); ok {
			t.Fatal("late publication restored the retired route")
		}
		status := findRetryStatus(t, snapshot, "target")
		if status.State != serverStateDisabled || !status.ProjectDisabled {
			t.Fatalf("target after stale publication = %+v", status)
		}
		manager.mu.Lock()
		connected := manager.servers["target"].conn != nil
		catalog := len(manager.servers["target"].catalog)
		manager.mu.Unlock()
		if connected || catalog != 0 {
			t.Fatalf("stale publication attached connection=%v catalog=%d", connected, catalog)
		}
	})

	t.Run("stale permissive retry input", func(t *testing.T) {
		dir := t.TempDir()
		fixture := newRetryFixture(t)
		fixture.Add("/denied")
		projectDir := filepath.Join(dir, ".pi")
		if err := os.MkdirAll(projectDir, 0o700); err != nil {
			t.Fatal(err)
		}
		projectPath := writeTestFile(t, projectDir, "mcp.json", `{"mcpServers":{`+projectDisabledHTTPEntry("target", fixture.URL("/denied"))+`}}`)
		trusted := Input{ProjectPath: projectPath, ProjectTrusted: true, Cwd: dir, ReadAvailable: true}
		manager := NewManager(Options{Input: trusted})
		t.Cleanup(func() {
			manager.Stop()
			manager.Wait()
		})
		manager.Reload(trusted)
		manager.applyReload(dequeueManagementTestReload(t, manager))
		awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
			_, ok := snapshot.Find("mcp__target__echo")
			return ok
		})
		malformedUser := writeTestFile(t, dir, "bad-user.json", `{"mcpServers":`)
		untrusted := Input{UserPath: malformedUser, ProjectPath: projectPath, ProjectTrusted: false, Cwd: dir, ReadAvailable: true}
		manager.Reload(untrusted)
		manager.applyReload(dequeueManagementTestReload(t, manager))
		manager.mu.Lock()
		before := manager.servers["target"]
		epochBefore := before.epoch
		manager.mu.Unlock()
		if before.status != serverStateFailed || before.errClass != "permission" {
			t.Fatalf("target after policy loss = %+v", manager.Snapshot().Servers)
		}
		if manager.Retry("target", trusted) {
			t.Fatal("stale permissive Retry input bypassed manager policy denial")
		}
		manager.mu.Lock()
		after := manager.servers["target"]
		epochAfter := after.epoch
		stateAfter := after.status
		manager.mu.Unlock()
		if epochAfter != epochBefore || stateAfter != serverStateFailed {
			t.Fatalf("denied retry changed target epoch/state: %d/%q, want %d/failed", epochAfter, stateAfter, epochBefore)
		}
		if got := fixture.InitializeCount("/denied"); got != 1 {
			t.Fatalf("denied retry started %d initialize requests, want 1 total", got)
		}
	})

	t.Run("previous failed epoch", func(t *testing.T) {
		dir := t.TempDir()
		fixture := newRetryFixture(t)
		targetEndpoint := fixture.Add("/target")
		targetEndpoint.QueueInitializeStatus(http.StatusForbidden)
		configPath := writeProjectDisabledConfigFile(t, dir, projectDisabledHTTPEntry("target", fixture.URL("/target")))
		input := Input{UserPath: configPath, Cwd: dir, ReadAvailable: true}
		manager := NewManager(Options{Input: input})
		manager.Start()
		t.Cleanup(func() {
			manager.Stop()
			manager.Wait()
		})
		awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
			status := findOptionalStatus(snapshot, "target")
			return status != nil && status.State == serverStateFailed && status.ErrorClass == "auth"
		})
		first, ok := manager.ServerDetail("target")
		if !ok || !first.CanRetry {
			t.Fatalf("first failed detail = %+v ok=%v", first, ok)
		}
		targetEndpoint.QueueInitializeStatus(http.StatusForbidden)
		if !manager.Retry("target", input) {
			t.Fatal("retry from first failure was refused")
		}
		awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
			status := findOptionalStatus(snapshot, "target")
			return status != nil && status.State == serverStateFailed && status.ErrorClass == "auth"
		})
		second, ok := manager.ServerDetail("target")
		if !ok || !second.CanRetry || second.Epoch == first.Epoch {
			t.Fatalf("second failed detail = %+v, first epoch %d", second, first.Epoch)
		}
		if manager.RetryFailed("target", first.Epoch, input) {
			t.Fatal("stale picker retry replaced a later failed epoch")
		}
		after, ok := manager.ServerDetail("target")
		if !ok || after.Epoch != second.Epoch || after.Status.State != serverStateFailed {
			t.Fatalf("target after stale picker retry = %+v, want failed epoch %d", after, second.Epoch)
		}
		if attempts := targetEndpoint.initializeAttempts.Load(); attempts != 2 {
			t.Fatalf("initialize attempts after stale picker retry = %d, want 2", attempts)
		}
	})
}

func TestMCPRetryBackoff(t *testing.T) {
	dir := t.TempDir()
	fixture := newRetryFixture(t)
	targetEndpoint := fixture.Add("/target")
	targetEndpoint.QueueInitializeStatus(http.StatusForbidden)
	configPath := writeProjectDisabledConfigFile(t, dir, projectDisabledHTTPEntry("target", fixture.URL("/target")))
	input := Input{UserPath: configPath, Cwd: dir, ReadAvailable: true}

	sleepEntered := make(chan struct{})
	sleepResult := make(chan bool, 4)
	releaseSleep := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(releaseSleep) })
	var sleepEnteredOnce sync.Once
	var sleepCalls atomic.Int64
	sleep := func(ctx context.Context, _ time.Duration) bool {
		sleepCalls.Add(1)
		sleepEnteredOnce.Do(func() { close(sleepEntered) })
		ok := false
		select {
		case <-ctx.Done():
			ok = false
		case <-releaseSleep:
			ok = true
		}
		select {
		case sleepResult <- ok:
		default:
		}
		return ok
	}
	manager := NewManager(Options{Input: input, sleep: sleep})
	manager.Start()
	t.Cleanup(func() {
		manager.Stop()
		manager.Wait()
	})
	awaitMCPTestSnapshot(t, manager, func(snapshot *Snapshot) bool {
		status := findOptionalStatus(snapshot, "target")
		return status != nil && status.State == serverStateFailed && status.ErrorClass == "auth"
	})
	if calls := sleepCalls.Load(); calls != 0 {
		t.Fatalf("non-transient initial 403 called sleep %d times", calls)
	}

	targetEndpoint.QueueInitializeStatus(http.StatusServiceUnavailable)
	if !manager.Retry("target", input) {
		t.Fatal("retry was refused")
	}
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	select {
	case <-sleepEntered:
	case <-timer.C:
		t.Fatal("timeout waiting for retry backoff sleep entry")
	}
	if snapshot := manager.Snapshot(); findRetryStatus(t, snapshot, "target").State != serverStateConnecting {
		t.Fatalf("target during backoff = %+v, want connecting", snapshot.Servers)
	}
	if !manager.SetProjectDisabled("target", true) {
		t.Fatal("disable during backoff was refused")
	}
	select {
	case ok := <-sleepResult:
		if ok {
			t.Fatal("sleep hook returned true after context cancellation")
		}
	case <-timer.C:
		t.Fatal("sleep hook did not observe context cancellation before Stop")
	}
	snapshot := manager.Snapshot()
	targetStatus := findRetryStatus(t, snapshot, "target")
	if targetStatus.State != serverStateDisabled || !targetStatus.ProjectDisabled {
		t.Fatalf("target after disable during backoff = %+v", targetStatus)
	}
	if _, ok := snapshot.Find("mcp__target__echo"); ok {
		t.Fatal("target route published while disabled during backoff")
	}
	manager.Stop()
	manager.Wait()
	releaseOnce.Do(func() { close(releaseSleep) })
	if attempts := targetEndpoint.initializeAttempts.Load(); attempts != 2 {
		t.Fatalf("final initialize attempts = %d, want initial 403 plus one manual attempt", attempts)
	}
	if calls := sleepCalls.Load(); calls != 1 {
		t.Fatalf("sleep hook calls = %d, want 1", calls)
	}
}
