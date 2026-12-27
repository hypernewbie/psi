//go:build unix

package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hypernewbie/psi/internal/loop"
	"github.com/hypernewbie/psi/internal/session"
)

func TestActualAppLoopStopWorksWhileTurnIsRunning(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	started, release := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `event: message_start
data: {"message":{"id":"halt","model":"synthetic-model","usage":{"input_tokens":1}}}

event: content_block_start
data: {"index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"index":0,"delta":{"type":"text_delta","text":"HALTED_TURN"}}

`)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(started)
		<-release
		fmt.Fprint(w, `event: content_block_stop
data: {"index":0}

event: message_delta
data: {"delta":{"stop_reason":"end_turn"}}

event: message_stop
data: {}

`)
	}))
	defer server.Close()
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"synthetic-model","defaultThinkingLevel":"off","defaultTools":[],"compaction":{"enabled":false},"outputPad":0}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), fmt.Sprintf(`{"providers":{"anthropic":{"models":[{"id":"synthetic-model","api":"anthropic-messages","baseUrl":%q,"contextWindow":65536,"maxTokens":4096,"reasoning":false,"input":["text"]}]}}}`, strings.TrimRight(server.URL, "/")))
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"synthetic-loop-key"}}`)

	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
	q.prompt()
	q.write("/loop goal finish the current task\r")
	<-started
	q.wait("HALTED_TURN")
	q.write("/loop-stop\r")
	q.wait("Loop stopped")
	close(release)
	q.prompt()
	if requests.Load() != 1 {
		t.Fatalf("provider requests after loop stop = %d, want 1", requests.Load())
	}
	q.write("/quit\r")
	q.finish()
}

func TestActualAppGoalLoopConfirmsClaimBeforeClosing(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	var requests atomic.Int32
	var bodiesMu sync.Mutex
	var bodies [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		bodiesMu.Lock()
		bodies = append(bodies, body)
		bodiesMu.Unlock()
		turn := int(requests.Add(1))
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn {
		case 1:
			fmt.Fprint(w, "event: message_start\ndata: {\"message\":{\"id\":\"loop-1\",\"model\":\"synthetic-model\",\"usage\":{\"input_tokens\":1}}}\n\n")
			fmt.Fprint(w, "event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"done-1\",\"name\":\"loop_done\",\"input\":{\"reason\":\"first iteration complete\"}}}\n\n")
			fmt.Fprint(w, "event: content_block_stop\ndata: {\"index\":0}\n\nevent: message_delta\ndata: {\"delta\":{\"stop_reason\":\"tool_use\"}}\n\nevent: message_stop\ndata: {}\n\n")
		case 2:
			fmt.Fprint(w, "event: message_start\ndata: {\"message\":{\"id\":\"loop-2\",\"model\":\"synthetic-model\",\"usage\":{\"input_tokens\":1}}}\n\n")
			fmt.Fprint(w, "event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"approve-1\",\"name\":\"loop_approve\",\"input\":{\"verdict\":\"reached\",\"reason\":\"verified the work\"}}}\n\n")
			fmt.Fprint(w, "event: content_block_stop\ndata: {\"index\":0}\n\nevent: message_delta\ndata: {\"delta\":{\"stop_reason\":\"tool_use\"}}\n\nevent: message_stop\ndata: {}\n\n")
		default:
			fmt.Fprint(w, anthropicPTYText("LOOP_FINAL"))
		}
	}))
	defer server.Close()
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"synthetic-model","defaultThinkingLevel":"off","defaultTools":[],"compaction":{"enabled":false},"outputPad":0}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), fmt.Sprintf(`{"providers":{"anthropic":{"models":[{"id":"synthetic-model","api":"anthropic-messages","baseUrl":%q,"contextWindow":65536,"maxTokens":4096,"reasoning":false,"input":["text"]}]}}}`, strings.TrimRight(server.URL, "/")))
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"synthetic-loop-key"}}`)

	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
	q.prompt()
	q.write("/loop goal polish the implementation\r")
	q.wait("LOOP_FINAL")
	q.prompt()
	if requests.Load() != 3 {
		t.Fatalf("provider requests = %d, want 3", requests.Load())
	}
	q.write("/quit\r")
	q.finish()

	bodiesMu.Lock()
	defer bodiesMu.Unlock()
	var requestsJSON []map[string]any
	for _, body := range bodies {
		var request map[string]any
		if err := json.Unmarshal(body, &request); err != nil {
			t.Fatal(err)
		}
		requestsJSON = append(requestsJSON, request)
	}
	// Request 1 exposes the goal loop's single verb and the always-available
	// history tool. A goal loop has no loop_next: the controller advances it.
	if !strings.Contains(string(bodies[0]), "loop_done") || !strings.Contains(string(bodies[0]), "Iteration 1") {
		t.Fatalf("request 1 lacks the working-phase tool/instructions: %s", bodies[0])
	}
	if tools := requestsJSON[0]["tools"].([]any); len(tools) != 2 ||
		tools[0].(map[string]any)["name"] != "loop_done" ||
		tools[1].(map[string]any)["name"] != "read_session" {
		t.Fatalf("request 1 tools = %#v", tools)
	}
	// Request 2 replaces loop_done with loop_approve.
	if !strings.Contains(string(bodies[1]), "loop_approve") || !strings.Contains(string(bodies[1]), "Confirmation check") {
		t.Fatalf("request 2 lacks the checking-phase tool/instructions: %s", bodies[1])
	}
	if tools := requestsJSON[1]["tools"].([]any); len(tools) != 2 || tools[0].(map[string]any)["name"] != "loop_approve" || tools[1].(map[string]any)["name"] != "read_session" {
		t.Fatalf("request 2 tools = %#v", tools)
	}
	// The confirmed loop is closed: only the history tool remains.
	if tools := requestsJSON[2]["tools"].([]any); len(tools) != 1 || tools[0].(map[string]any)["name"] != "read_session" {
		t.Fatalf("completed loop tool set: %#v", tools)
	}
	if strings.Contains(string(bodies[2]), "## Active Loop") {
		t.Fatalf("completed loop system prompt stayed active: %s", bodies[2])
	}
}

func TestActualAppListLoopTwoItems(t *testing.T) {
	testActualAppListLoop(t, "/loop [alpha,beta] Review {}", []string{"Review alpha", "Review beta"}, false)
}

func TestActualAppListLoopQuotedItems(t *testing.T) {
	testActualAppListLoop(t, `/loop [correctness, "timeouts, retries", tests] Review {} in the current diff.`, []string{
		"Review correctness in the current diff.", "Review timeouts, retries in the current diff.", "Review tests in the current diff.",
	}, true)
}

func testActualAppListLoop(t *testing.T, command string, tasks []string, readHistory bool) {
	t.Helper()
	requestTasks := tasks
	if readHistory {
		requestTasks = append([]string{tasks[0]}, tasks...)
	}
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	var mu sync.Mutex
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, request)
		turn := len(requests)
		mu.Unlock()
		if turn > len(requestTasks) {
			t.Errorf("unexpected request %d", turn)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: message_start\ndata: {\"message\":{\"id\":\"list-%d\",\"model\":\"m\",\"usage\":{\"input_tokens\":1}}}\n\n", turn)
		name, args := "loop_next", `{}`
		if readHistory && turn == 1 {
			name, args = "read_session", `{"action":"list"}`
		}
		fmt.Fprintf(w, "event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"control-%d\",\"name\":%q,\"input\":%s}}\n\n", turn, name, args)
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"index\":0}\n\nevent: message_delta\ndata: {\"delta\":{\"stop_reason\":\"tool_use\"}}\n\nevent: message_stop\ndata: {}\n\n")
	}))
	defer server.Close()
	bumpReviewSettings(t, agentDir, server.URL)

	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
	q.prompt()
	q.write(command + "\r")
	q.waitScreen(fmt.Sprintf("Loop complete — all %d items done.", len(tasks)))
	q.write("/quit\r")
	q.finish()

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != len(requestTasks) {
		t.Fatalf("provider requests = %d, want %d; screen: %s", len(requests), len(requestTasks), q.screen.Text())
	}
	for index, task := range requestTasks {
		request := requests[index]
		definitions := request["tools"].([]any)
		if len(definitions) != 3 || definitions[0].(map[string]any)["name"] != "loop_next" || definitions[1].(map[string]any)["name"] != "loop_pause" || definitions[2].(map[string]any)["name"] != "read_session" {
			t.Fatalf("request %d tools = %#v", index+1, definitions)
		}
		system, _ := json.Marshal(request["system"])
		users, _ := json.Marshal(bumpRequestUsers(request))
		if !strings.Contains(string(system), task) || !strings.Contains(string(users), task) {
			t.Fatalf("request %d lacks %q in system or task messages", index+1, task)
		}
		for _, futureTask := range requestTasks[index+1:] {
			if futureTask != task && (strings.Contains(string(system), futureTask) || strings.Contains(string(users), futureTask)) {
				t.Fatalf("request %d exposed the future task %q", index+1, futureTask)
			}
		}
		if readHistory && index == 1 {
			last := request["messages"].([]any)
			encoded, _ := json.Marshal(last[len(last)-1])
			if !strings.Contains(string(encoded), "tool_result") || strings.Contains(string(encoded), "is_error\":true") {
				t.Fatalf("history tool did not succeed: %s", encoded)
			}
			if strings.Contains(string(encoded), "timeouts, retries") || strings.Contains(string(encoded), "list-definition") {
				t.Fatal("history tool exposed the saved list definition")
			}
		}
	}

	sessions, err := session.Discover(session.DefaultSessionDir(work, agentDir))
	if err != nil || len(sessions) != 1 {
		t.Fatalf("session discover = %v, %v", sessions, err)
	}
	reopened, err := session.OpenFile(sessions[0].Path, work, true)
	if err != nil {
		t.Fatal(err)
	}
	controller := loop.NewController(reopened)
	if err := controller.Reconstruct(); err != nil {
		t.Fatal(err)
	}
	if state := controller.Snapshot(); state.Active || !state.Done || state.MaxSteps != len(tasks) || state.CurrentStep != len(tasks) {
		t.Fatalf("reconstructed state = %+v", state)
	}
	path, err := reopened.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	var definitions, iterations, completions int
	for _, entry := range path {
		if entry.Custom != nil && entry.Custom.CustomType == loop.StateEntryType {
			var tag struct{ Kind string }
			if err := json.Unmarshal(entry.Custom.Data, &tag); err != nil {
				t.Fatal(err)
			}
			if tag.Kind == "list-definition" {
				definitions++
			}
		}
		if msg := entry.CustomMessage; msg != nil {
			switch msg.CustomType {
			case loop.IterationMessageType:
				iterations++
				content, _ := msg.Content.(string)
				if iterations >= len(tasks) || msg.Display || !strings.Contains(content, tasks[iterations]) {
					t.Fatalf("next iteration = %+v", msg)
				}
			case loop.CompleteMessageType:
				completions++
				if !msg.Display {
					t.Fatal("completion is hidden")
				}
			}
		}
	}
	if definitions != 1 || iterations != len(tasks)-1 || completions != 1 {
		t.Fatalf("definitions=%d iterations=%d completions=%d", definitions, iterations, completions)
	}
}

func TestActualAppListLoopReload(t *testing.T) {
	const partial = "LIST_RELOAD_PARTIAL"
	const initial = "LIST_INITIAL_INSTRUCTIONS"
	const updated = "LIST_UPDATED_INSTRUCTIONS"
	var requests atomic.Int32
	bodies := make(chan map[string]any, 3)
	stop := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		turn := requests.Add(1)
		if turn > 3 {
			t.Errorf("unexpected request %d", turn)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		bodies <- body
		w.Header().Set("Content-Type", "text/event-stream")
		if turn == 2 {
			compactHoldPartial(w, req, partial, stop)
			return
		}
		fmt.Fprintf(w, `event: message_start
data: {"message":{"id":"reload-%d","model":"m","usage":{"input_tokens":1}}}

event: content_block_start
data: {"index":0,"content_block":{"type":"tool_use","id":"next-%d","name":"loop_next","input":{}}}

event: content_block_stop
data: {"index":0}

event: message_delta
data: {"delta":{"stop_reason":"tool_use"}}

event: message_stop
data: {}

`, turn, turn)
	}))
	defer server.Close()
	defer close(stop)
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	bumpReviewSettings(t, agentDir, server.URL)
	instructions := filepath.Join(work, "AGENTS.md")
	writeAppFile(t, instructions, initial+"\n")
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
	q.prompt()
	q.write("/loop [alpha,beta] Review {}\r")
	q.wait(partial)
	writeAppFile(t, instructions, updated+"\n")
	q.write("/reload\r")
	q.waitScreen("Loop complete — all 2 items done.")
	q.write("/quit\r")
	q.finish()
	if got := requests.Load(); got != 3 {
		t.Fatalf("requests = %d, want 3", got)
	}
	for i, want := range []struct{ task, instructions string }{{"Review alpha", initial}, {"Review beta", initial}, {"Review beta", updated}} {
		body := <-bodies
		system, _ := json.Marshal(body["system"])
		if !strings.Contains(string(system), want.task) || !strings.Contains(string(system), want.instructions) {
			t.Fatalf("request %d lacks current task or instructions", i+1)
		}
		if i == 2 && strings.Contains(string(system), initial) {
			t.Fatal("retried request kept old instructions")
		}
	}
	sessions, err := session.Discover(session.DefaultSessionDir(work, agentDir))
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %v, %v", sessions, err)
	}
	reopened, err := session.OpenFile(sessions[0].Path, work, true)
	if err != nil {
		t.Fatal(err)
	}
	path, err := reopened.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	var users, iterations, interruptions, completions int
	for _, e := range path {
		if e.Message != nil {
			if e.Message.Message.User != nil {
				users++
			}
			if a := e.Message.Message.Assistant; a != nil && a.StopReason == "aborted" {
				interruptions++
			}
		}
		if e.CustomMessage != nil {
			switch e.CustomMessage.CustomType {
			case loop.IterationMessageType:
				iterations++
			case loop.CompleteMessageType:
				completions++
			}
		}
	}
	if users != 1 || iterations != 1 || interruptions != 1 || completions != 1 {
		t.Fatalf("saved users=%d iterations=%d interruptions=%d completions=%d", users, iterations, interruptions, completions)
	}
}

func TestActualAppListLoopInterruptedStream(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := requests.Add(1); n != 1 {
			t.Errorf("unexpected request %d", n)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		// The tool call and stop reason arrive, but the response lacks the
		// final message_stop event that makes the stream complete.
		fmt.Fprint(w, `event: message_start
data: {"message":{"id":"cut-off","model":"m","usage":{"input_tokens":1}}}

event: content_block_start
data: {"index":0,"content_block":{"type":"tool_use","id":"incomplete-next","name":"loop_next","input":{}}}

event: content_block_stop
data: {"index":0}

event: message_delta
data: {"delta":{"stop_reason":"tool_use"}}

`)
	}))
	defer server.Close()
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	bumpReviewSettings(t, agentDir, server.URL)
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
	q.prompt()
	q.write("/loop [alpha,beta] Review {}\r")
	q.waitScreen("incomplete provider response")
	q.write("/quit\r")
	q.finish()
	if n := requests.Load(); n != 1 {
		t.Fatalf("requests=%d, want 1", n)
	}
	sessions, err := session.Discover(session.DefaultSessionDir(work, agentDir))
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %v, %v", sessions, err)
	}
	store, err := session.OpenFile(sessions[0].Path, work, true)
	if err != nil {
		t.Fatal(err)
	}
	c := loop.NewController(store)
	if err := c.Reconstruct(); err != nil {
		t.Fatal(err)
	}
	if state := c.Snapshot(); state.CurrentStep != 0 || !state.Active || state.Done {
		t.Fatalf("incomplete stream advanced the list: %+v", state)
	}
	entries, err := store.ActiveCustomEntries(loop.StateEntryType)
	if err != nil || len(entries) != 1 {
		t.Fatalf("list writes=%d, err=%v", len(entries), err)
	}
	for _, e := range mustActivePath(t, store) {
		if e.Message != nil && e.Message.Message.Role == "toolResult" {
			t.Fatal("incomplete stream executed a tool")
		}
	}
}

func TestActualAppListLoopPause(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	var mu sync.Mutex
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, request)
		turn := len(requests)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case turn <= 9:
			fmt.Fprint(w, anthropicPTYText(fmt.Sprintf("PLAIN_REPLY_%02d", turn)))
		case turn == 10:
			fmt.Fprint(w, `event: message_start
data: {"message":{"id":"pause","model":"m","usage":{"input_tokens":1}}}

event: content_block_start
data: {"index":0,"content_block":{"type":"tool_use","id":"pause-1","name":"loop_pause","input":{"reason":"NEED_DETAIL_42"}}}

event: content_block_stop
data: {"index":0}

event: message_delta
data: {"delta":{"stop_reason":"tool_use"}}

event: message_stop
data: {}

`)
		case turn == 11:
			users, _ := json.Marshal(bumpRequestUsers(request))
			if !strings.Contains(string(users), "CLARIFICATION_42") {
				t.Error("provider was called before the clarification arrived")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, anthropicPTYText("AFTER_CLARIFICATION"))
		default:
			t.Errorf("unexpected request %d", turn)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	bumpReviewSettings(t, agentDir, server.URL)

	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
	q.prompt()
	q.write("/loop [alpha,beta] Review {}\r")
	q.waitScreen("List loop paused: NEED_DETAIL_42")
	q.waitScreen("/loop-stop")
	q.write("\r/bump\rCLARIFICATION_42\r")
	q.waitScreen("List loop stopped after 10 replies")
	q.write("/quit\r")
	q.finish()

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 11 {
		t.Fatalf("requests = %d, want 11", len(requests))
	}
	system, _ := json.Marshal(requests[10]["system"])
	messages := requests[10]["messages"].([]any)
	last, _ := json.Marshal(messages[len(messages)-1])
	users, _ := json.Marshal(bumpRequestUsers(requests[10]))
	if !strings.Contains(string(system), "Review alpha") || strings.Contains(string(system), "Review beta") ||
		!strings.Contains(string(last), "CLARIFICATION_42") || strings.Count(string(users), "CLARIFICATION_42") != 1 {
		t.Fatalf("resumed wrong item or answer: %s, %s", system, last)
	}
}

// A count loop advances on loop_next, does not count that iteration again at
// the turn end, and closes itself after the last pass.
func TestActualAppCountLoopCompletesAfterLoopNext(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	var requests atomic.Int32
	var bodiesMu sync.Mutex
	var bodies [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		bodiesMu.Lock()
		bodies = append(bodies, body)
		bodiesMu.Unlock()
		turn := int(requests.Add(1))
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn {
		case 1:
			fmt.Fprint(w, "event: message_start\ndata: {\"message\":{\"id\":\"pass-1\",\"model\":\"synthetic-model\",\"usage\":{\"input_tokens\":1}}}\n\n")
			fmt.Fprint(w, "event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"next-1\",\"name\":\"loop_next\",\"input\":{\"summary\":\"first pass done\"}}}\n\n")
			fmt.Fprint(w, "event: content_block_stop\ndata: {\"index\":0}\n\nevent: message_delta\ndata: {\"delta\":{\"stop_reason\":\"tool_use\"}}\n\nevent: message_stop\ndata: {}\n\n")
		case 2:
			fmt.Fprint(w, anthropicPTYText("PASS_TWO_WORK"))
		default:
			fmt.Fprint(w, anthropicPTYText("PASS_TWO_CONTINUED"))
		}
	}))
	defer server.Close()
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"synthetic-model","defaultThinkingLevel":"off","defaultTools":[],"compaction":{"enabled":false},"outputPad":0}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), fmt.Sprintf(`{"providers":{"anthropic":{"models":[{"id":"synthetic-model","api":"anthropic-messages","baseUrl":%q,"contextWindow":65536,"maxTokens":4096,"reasoning":false,"input":["text"]}]}}}`, strings.TrimRight(server.URL, "/")))
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"synthetic-loop-key"}}`)

	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
	q.prompt()
	q.write("/loop 2 polish the implementation\r")
	q.wait("PASS_TWO_CONTINUED")
	q.prompt()
	if requests.Load() != 3 {
		t.Fatalf("provider requests = %d, want 3", requests.Load())
	}
	q.write("/quit\r")
	q.finish()

	// The completion notice is durable in the transcript (visible when the
	// session is reopened) even though the run ends without another turn.
	sessions, err := session.Discover(session.DefaultSessionDir(work, agentDir))
	if err != nil || len(sessions) != 1 {
		t.Fatalf("session discover = %v, %v", sessions, err)
	}
	reopened, err := session.OpenFile(sessions[0].Path, work, true)
	if err != nil {
		t.Fatal(err)
	}
	path, err := reopened.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	notices := 0
	var state loop.State
	for _, entry := range path {
		if entry.CustomMessage != nil && entry.CustomMessage.CustomType == loop.CompleteMessageType {
			notices++
			if !entry.CustomMessage.Display {
				t.Fatal("completion notice is hidden")
			}
		}
		if entry.Custom != nil && entry.Custom.CustomType == loop.StateEntryType {
			if err := json.Unmarshal(entry.Custom.Data, &state); err != nil {
				t.Fatal(err)
			}
		}
	}
	if notices != 1 || state.Active || !state.Done || state.MaxSteps != 2 || state.CurrentStep != 2 {
		t.Fatalf("notices=%d state=%+v", notices, state)
	}

	bodiesMu.Lock()
	defer bodiesMu.Unlock()
	for index, want := range []string{"Pass 1 of 2", "Pass 2 of 2", "The loop is still active — pass 2/2."} {
		if !strings.Contains(string(bodies[index]), want) {
			t.Fatalf("request %d lacks %q: %s", index+1, want, bodies[index])
		}
	}
}
