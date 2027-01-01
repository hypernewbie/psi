//go:build acceptance && (unix || windows)

package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSubagentReloadDoesNotReplayResearcherControls(t *testing.T) {
	binary := subagentAcceptanceBinary(t)
	dirs := subagentAcceptanceSetup(t)
	mcp := newMCPPanelHTTPFixture(t)
	endpoint := mcp.EmptyEndpoint("/barrier")
	mcpStarted := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	releaseMCP := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	finishMCP := [2]func(){
		sync.OnceFunc(func() { close(releaseMCP[0]) }),
		sync.OnceFunc(func() { close(releaseMCP[1]) }),
	}
	t.Cleanup(finishMCP[0])
	t.Cleanup(finishMCP[1])
	var mcpCalls atomic.Int32
	endpoint.server.AddTool(&sdk.Tool{
		Name: "hold", Description: "Hold the first tool result in each batch.",
		InputSchema: map[string]any{"type": "object"},
	}, func(ctx context.Context, _ *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		i := mcpCalls.Add(1) - 1
		if i >= int32(len(mcpStarted)) {
			t.Error("reload repeated the barrier call")
			return &sdk.CallToolResult{IsError: true}, nil
		}
		close(mcpStarted[i])
		select {
		case <-releaseMCP[i]:
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "Released."}}}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	writeAppFile(t, filepath.Join(dirs.agentDir, "mcp.json"), `{"mcpServers":{`+mcp.ServerEntry("barrier", "/barrier")+`}}`)

	const task = "Start the reload fixture assignment."
	const inspect = "Inspect the retained researcher."
	const workerTask = "Research the reload fixture."
	const answer = "Retained researcher answer."
	const oldContext = "Approved context before reload."
	const newContext = "Approved context after reload."
	const nextTask = "Start the next assignment with the new model."
	const nextWorker = "Research using the new selection."
	const nextAnswer = "New route and context verified."
	const send = "Send a correction to the new assignment."
	const correction = "Check the new input file instead."
	contextPath := filepath.Join(dirs.agentDir, "AGENTS.override.md")
	writeAppFile(t, contextPath, oldContext)
	const barrierTool = "mcp__barrier__hold"
	// The concurrent MCP call holds the first result. The internal spawn can
	// publish while ordered tool-result persistence is blocked behind it.
	const batch = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"barrier-call","type":"function","function":{"name":"mcp__barrier__hold","arguments":"{}"}},{"index":1,"id":"reload-spawn","type":"function","function":{"name":"agent_spawn","arguments":"{\"task\":\"Research the reload fixture.\"}"}}]},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n"
	var launches, originals, sends, nextLaunches atomic.Int32
	workerStarted, releaseWorker := make(chan struct{}), make(chan struct{})
	finishWorker := sync.OnceFunc(func() { close(releaseWorker) })
	nextStarted, releaseNext := make(chan struct{}), make(chan struct{})
	finishNext := sync.OnceFunc(func() { close(releaseNext) })
	server := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
		fail := func(reason string) {
			t.Error(reason)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
		var request struct {
			Model    string
			Messages []subagentAcceptanceMessage
			Tools    []struct{ Function struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) == 0 {
			fail("invalid reload fixture request")
			return
		}
		var current, runID, nextID, system string
		for _, message := range request.Messages {
			if message.Role == "system" {
				system += message.Content
			}
			if message.Role == "user" {
				current = message.Content
			}
			if message.ToolCallID == "next-spawn" {
				var result struct {
					ID string `json:"run_id"`
				}
				_ = json.Unmarshal([]byte(message.Content), &result)
				nextID = result.ID
			}
			if message.ToolCallID == "reload-spawn" {
				var result struct {
					ID string `json:"run_id"`
				}
				_ = json.Unmarshal([]byte(message.Content), &result)
				runID = result.ID
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		last := request.Messages[len(request.Messages)-1]
		switch current {
		case workerTask:
			if request.Model != "researcher-test" || !strings.Contains(system, oldContext) || strings.Contains(system, newContext) {
				fail("active worker changed its selected model or instructions")
				return
			}
			if last.ToolCallID == "route-retained" {
				_, _ = io.WriteString(w, subagentCompletionSSE(answer))
				return
			}
			if last.Role != "user" || launches.Add(1) != 1 {
				fail("reload launched a second researcher")
				return
			}
			close(workerStarted)
			select {
			case <-releaseWorker:
				_, _ = io.WriteString(w, subagentToolCallSSE(t, "route-retained", "agent_report", map[string]any{"text": "Retained route."}))
			case <-r.Context().Done():
				fail("reload cancelled the accepted researcher")
			}
		case task:
			if originals.Add(1) != 1 {
				fail("reload replayed the prompt after researcher acceptance")
				return
			}
			for _, tool := range request.Tools {
				if tool.Function.Name == barrierTool {
					_, _ = io.WriteString(w, batch)
					return
				}
			}
			fail("reload fixture lacks the barrier tool")
		case inspect:
			if runID == "" {
				fail("settled spawn result lost the accepted run ID")
				return
			}
			last := request.Messages[len(request.Messages)-1]
			if last.Role == "user" {
				_, _ = io.WriteString(w, subagentToolCallSSE(t, "verify-reload", "agent_inspect", map[string]any{"run_id": runID}))
			} else if last.ToolCallID == "verify-reload" && strings.Contains(last.Content, answer) && strings.Contains(last.Content, runID) {
				_, _ = io.WriteString(w, subagentCompletionSSE("Retained result verified."))
			} else {
				fail("researcher could not be inspected after reload")
			}
		case nextTask:
			if last.Role == "user" {
				_, _ = io.WriteString(w, subagentToolCallSSE(t, "next-spawn", "agent_spawn", map[string]any{"task": nextWorker}))
				return
			}
			if last.ToolCallID != "next-spawn" || !strings.Contains(last.Content, `"run_id"`) {
				fail("new researcher was not accepted")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("New assignment launched."))
		case nextWorker:
			if request.Model != "researcher-next" || !strings.Contains(system, newContext) || strings.Contains(system, oldContext) {
				fail("new worker did not use the new model and refreshed instructions")
				return
			}
			if last.Role != "user" || nextLaunches.Add(1) != 1 {
				fail("reload repeated the new worker's initial request")
				return
			}
			close(nextStarted)
			select {
			case <-releaseNext:
				_, _ = io.WriteString(w, subagentCompletionSSE("Initial answer before applying the correction."))
			case <-r.Context().Done():
				fail("new researcher stopped before the fixture released it")
			}
		case correction:
			count := 0
			for _, message := range request.Messages {
				if message.Role == "user" && message.Content == correction {
					count++
				}
			}
			if last.Role != "user" || count != 1 {
				fail("reload correction was not appended exactly once")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE(nextAnswer))
		case send:
			if sends.Add(1) != 1 || last.Role != "user" || nextID == "" {
				fail("reload replayed the prompt after correction dispatch")
				return
			}
			_, _ = io.WriteString(w, subagentToolBatchRawSSE(t,
				subagentTestCall{"send-barrier", barrierTool, `{}`},
				subagentTestCall{"reload-send", "agent_send", `{"run_id":"` + nextID + `","text":"` + correction + `"}`},
			))
		default:
			fail("unexpected task in reload fixture")
		}
	})
	t.Cleanup(finishWorker)
	t.Cleanup(finishNext)
	subagentInteractiveProfile(t, dirs, server.URL)
	writeAppFile(t, filepath.Join(dirs.agentDir, "models.json"), `{"providers":{"local-openai":{"api":"openai-completions","apiKey":"synthetic-host-secret","baseUrl":"`+server.URL+`/v1","models":[{"id":"researcher-test","contextWindow":32000,"maxTokens":4096},{"id":"researcher-next","contextWindow":32000,"maxTokens":4096}]}}}`)
	q := startSubagentInteractivePTY(t, binary, dirs, "--session-dir", dirs.session, "--deny-project", "--no-skills")
	q.prompt()
	q.write("/agents on\r")
	q.wait("not a workspace sandbox")
	q.write("/mcp\r")
	q.waitScreen("barrier · ready")
	q.write("\x1b")
	q.prompt()
	q.write(task + "\r")
	waitSubagentInteractiveEvent(t, mcpStarted[0], "earlier MCP call")
	waitSubagentInteractiveEvent(t, workerStarted, "accepted researcher model request")
	assertSubagentResultNotSaved(t, dirs.session, "reload-spawn")
	writeAppFile(t, contextPath, newContext)
	q.write("/model local-openai/researcher-next\r")
	q.wait("Model: researcher-next")
	q.write("/reload\r")
	q.wait("Cancelling the run for reload.")
	finishMCP[0]()
	q.wait("Reloaded themes")
	finishWorker()
	q.wait("Researcher completed")
	q.write(inspect + "\r")
	q.wait("Retained result verified.")
	q.write(nextTask + "\r")
	q.wait("New assignment launched.")
	waitSubagentInteractiveEvent(t, nextStarted, "new assignment's first model request")
	q.write(send + "\r")
	waitSubagentInteractiveEvent(t, mcpStarted[1], "earlier tool call during correction")
	q.wait("Correction 1: queued")
	assertSubagentResultNotSaved(t, dirs.session, "reload-send")
	q.write("/reload\r")
	q.wait("Cancelling the run for reload.")
	finishMCP[1]()
	q.wait("Reloaded themes")
	finishNext()
	q.wait("Researcher completed")
	q.write("/agents\r")
	q.waitScreen(nextAnswer)
	q.write("/quit\r")
	q.finish()
	if launches.Load() != 1 || originals.Load() != 1 || sends.Load() != 1 || mcpCalls.Load() != 2 {
		t.Fatal("reload repeated the parent prompt or one of its tool calls")
	}
}

func assertSubagentResultNotSaved(t *testing.T, sessionDir, callID string) {
	t.Helper()
	files := 0
	err := filepath.WalkDir(sessionDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return err
		}
		files++
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, `"role":"toolResult"`) && strings.Contains(line, `"toolCallId":"`+callID+`"`) {
				t.Errorf("tool result %s was already saved at the reload barrier", callID)
			}
		}
		return nil
	})
	if err != nil || files != 1 {
		t.Fatalf("expected one parent transcript at reload, got %d (%v)", files, err)
	}
}
