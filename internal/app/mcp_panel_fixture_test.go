package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpPanelHTTPFixture is a portable loopback MCP fixture for app tests. It
// exposes distinct endpoint paths and never inspects request payloads beyond
// the JSON-RPC method.
type mcpPanelHTTPFixture struct {
	server    *httptest.Server
	mu        sync.Mutex
	endpoints map[string]*mcpPanelEndpoint
}

type mcpPanelEndpoint struct {
	fixture *mcpPanelHTTPFixture
	path    string
	server  *sdk.Server
	handler http.Handler

	initializeStatusesMu sync.Mutex
	initializeStatuses   []int

	initializes   atomic.Int64
	cancelledInit atomic.Int64
	toolLists     atomic.Int64
	toolCalls     atomic.Int64
	initEvents    chan int64
	cancelEvents  chan int64
	listEvents    chan int64
	callEvents    chan int64

	gateMu      sync.Mutex
	gateArmed   bool
	gateUsed    bool
	gateRelease chan struct{}
	gateReached chan struct{}
	releaseOnce sync.Once
}

func newMCPPanelHTTPFixture(t *testing.T) *mcpPanelHTTPFixture {
	t.Helper()
	fixture := &mcpPanelHTTPFixture{endpoints: map[string]*mcpPanelEndpoint{}}
	fixture.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.mu.Lock()
		endpoint := fixture.endpoints[r.URL.Path]
		fixture.mu.Unlock()
		if endpoint == nil {
			http.NotFound(w, r)
			return
		}
		endpoint.serveHTTP(w, r)
	}))
	t.Cleanup(func() {
		fixture.server.Close()
		fixture.mu.Lock()
		servers := make([]*sdk.Server, 0, len(fixture.endpoints))
		for _, endpoint := range fixture.endpoints {
			servers = append(servers, endpoint.server)
		}
		fixture.mu.Unlock()
		for _, server := range servers {
			for session := range server.Sessions() {
				_ = session.Close()
			}
		}
	})
	return fixture
}

func (f *mcpPanelHTTPFixture) URL() string { return f.server.URL }

func (f *mcpPanelHTTPFixture) URLFor(path string) string { return f.server.URL + path }

// ServerEntry returns one ordered mcpServers member with a direct route and a
// setup timeout longer than the test watchdogs.
func (f *mcpPanelHTTPFixture) ServerEntry(name, path string) string {
	return fmt.Sprintf("%q:{\"type\":\"http\",\"url\":%s,\"exposure\":\"direct\",\"timeout\":300}",
		name, strconv.Quote(f.URLFor(path)))
}

func (f *mcpPanelHTTPFixture) Endpoint(path string) *mcpPanelEndpoint {
	return f.endpoint(path, true)
}

func (f *mcpPanelHTTPFixture) EmptyEndpoint(path string) *mcpPanelEndpoint {
	return f.endpoint(path, false)
}

func (f *mcpPanelHTTPFixture) endpoint(path string, withEcho bool) *mcpPanelEndpoint {
	f.mu.Lock()
	defer f.mu.Unlock()
	if endpoint := f.endpoints[path]; endpoint != nil {
		return endpoint
	}
	endpoint := &mcpPanelEndpoint{
		fixture:      f,
		path:         path,
		initEvents:   make(chan int64, 64),
		cancelEvents: make(chan int64, 64),
		listEvents:   make(chan int64, 64),
		callEvents:   make(chan int64, 64),
	}
	mcpServer := sdk.NewServer(&sdk.Implementation{Name: "panel-fixture" + strings.ReplaceAll(path, "/", "-"), Version: "1"}, nil)
	if withEcho {
		mcpServer.AddTool(&sdk.Tool{
			Name:        "echo",
			Description: "Echo text from the panel fixture",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}},
		}, func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			text := "fixture-reply"
			var args map[string]any
			if json.Unmarshal(req.Params.Arguments, &args) == nil {
				if value, ok := args["text"].(string); ok {
					text = "MCP_PANEL_FIXTURE|" + value
				}
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}, nil
		})
	}
	endpoint.server = mcpServer
	endpoint.handler = sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return mcpServer }, nil)
	f.endpoints[path] = endpoint
	return endpoint
}

func signalMCPPanelEvent(channel chan int64, value int64) {
	select {
	case channel <- value:
	default:
	}
}

func (e *mcpPanelEndpoint) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.Body == nil {
		e.handler.ServeHTTP(w, r)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	r.Body.Close()
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var probe struct {
		Method string `json:"method"`
	}
	_ = json.Unmarshal(body, &probe)
	switch probe.Method {
	case "initialize":
		signalMCPPanelEvent(e.initEvents, e.initializes.Add(1))
		if status := e.nextInitializeStatus(); status != 0 {
			w.WriteHeader(status)
			return
		}
		if reached, release, held := e.claimInitializeGate(); held {
			close(reached)
			select {
			case <-release:
			case <-r.Context().Done():
				signalMCPPanelEvent(e.cancelEvents, e.cancelledInit.Add(1))
				return
			}
		}
	case "tools/list":
		signalMCPPanelEvent(e.listEvents, e.toolLists.Add(1))
	case "tools/call":
		signalMCPPanelEvent(e.callEvents, e.toolCalls.Add(1))
	}
	e.handler.ServeHTTP(w, r)
}

func (e *mcpPanelEndpoint) QueueInitializeStatus(statuses ...int) {
	e.initializeStatusesMu.Lock()
	e.initializeStatuses = append(e.initializeStatuses, statuses...)
	e.initializeStatusesMu.Unlock()
}

func (e *mcpPanelEndpoint) nextInitializeStatus() int {
	e.initializeStatusesMu.Lock()
	defer e.initializeStatusesMu.Unlock()
	if len(e.initializeStatuses) == 0 {
		return 0
	}
	status := e.initializeStatuses[0]
	e.initializeStatuses = e.initializeStatuses[1:]
	return status
}

func (e *mcpPanelEndpoint) claimInitializeGate() (chan struct{}, chan struct{}, bool) {
	e.gateMu.Lock()
	defer e.gateMu.Unlock()
	if !e.gateArmed || e.gateUsed {
		return nil, nil, false
	}
	e.gateUsed = true
	return e.gateReached, e.gateRelease, true
}

// HoldFirstInitialize holds the first initialize request after its body is
// read, until released or canceled. Cleanup releases the gate once.
func (e *mcpPanelEndpoint) HoldFirstInitialize(t *testing.T) {
	t.Helper()
	e.gateMu.Lock()
	e.gateArmed = true
	e.gateRelease = make(chan struct{})
	e.gateReached = make(chan struct{})
	e.gateMu.Unlock()
	t.Cleanup(e.ReleaseInitializeGate)
}

func (e *mcpPanelEndpoint) ReleaseInitializeGate() {
	e.gateMu.Lock()
	defer e.gateMu.Unlock()
	if e.gateRelease == nil {
		return
	}
	e.releaseOnce.Do(func() { close(e.gateRelease) })
}

func waitMCPPanelEvent(t *testing.T, what string, events <-chan int64, current func() int64, want int64) {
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

func (e *mcpPanelEndpoint) WaitInitializeHeld(t *testing.T) {
	t.Helper()
	e.gateMu.Lock()
	reached := e.gateReached
	e.gateMu.Unlock()
	if reached == nil {
		t.Fatal("no initialize gate was armed")
	}
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	select {
	case <-reached:
	case <-timer.C:
		t.Fatal("timeout waiting for the held initialize request")
	}
}

func (e *mcpPanelEndpoint) WaitInitialize(t *testing.T, want int64) {
	t.Helper()
	waitMCPPanelEvent(t, "initialize request on "+e.path, e.initEvents, e.initializes.Load, want)
}

func (e *mcpPanelEndpoint) WaitInitializeCancelled(t *testing.T, want int64) {
	t.Helper()
	waitMCPPanelEvent(t, "cancelled initialize request on "+e.path, e.cancelEvents, e.cancelledInit.Load, want)
}

func (e *mcpPanelEndpoint) WaitToolList(t *testing.T, want int64) {
	t.Helper()
	waitMCPPanelEvent(t, "tools/list request on "+e.path, e.listEvents, e.toolLists.Load, want)
}

func (e *mcpPanelEndpoint) WaitToolCall(t *testing.T, want int64) {
	t.Helper()
	waitMCPPanelEvent(t, "tools/call request on "+e.path, e.callEvents, e.toolCalls.Load, want)
}
