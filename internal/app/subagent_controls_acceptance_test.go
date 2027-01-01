//go:build acceptance && (unix || windows)

package app

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestSubagentInteractiveCorrections(t *testing.T) {
	binary := subagentAcceptanceBinary(t)
	dirs := subagentAcceptanceSetup(t)
	const task = "Launch the correction fixture."
	const work = "Research the correction fixture."
	const correct = "Send the second correction."
	const correction = "Use the other input file."
	const afterOff = "Verify that the researcher tools were removed."
	const afterSwitch = "Verify this is a new session."
	held := [3]chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	release := [3]chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	var finish [3]func()
	for i, ch := range release {
		finish[i] = sync.OnceFunc(func() { close(ch) })
	}
	releaseParent := make(chan struct{})
	finishParent := sync.OnceFunc(func() { close(releaseParent) })
	var mu sync.Mutex
	var id string
	var workerCalls int
	server := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
		fail := func(reason string) {
			t.Error(reason)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
		var req struct {
			Messages []subagentAcceptanceMessage
			Tools    []struct{ Function struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 {
			fail("invalid request")
			return
		}
		var users []string
		var guide bool
		for _, msg := range req.Messages {
			if msg.Role == "user" {
				users = append(users, msg.Content)
			}
			if msg.Role == "system" && strings.Contains(msg.Content, "<researcher>") {
				guide = true
			}
		}
		worker, hasParentTools := false, false
		for _, tool := range req.Tools {
			worker = worker || tool.Function.Name == "agent_report"
			hasParentTools = hasParentTools || strings.HasPrefix(tool.Function.Name, "agent_")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if worker {
			mu.Lock()
			i := workerCalls
			workerCalls++
			mu.Unlock()
			if i >= len(held) || len(users) != i+1 || users[0] != work {
				fail("worker saw extra, missing or repeated correction input")
				return
			}
			for _, msg := range users[1:] {
				if msg != correction {
					fail("worker saw input other than the two identical corrections")
					return
				}
			}
			close(held[i])
			select {
			case <-release[i]:
				_, _ = io.WriteString(w, subagentCompletionSSE("Worker response."))
			case <-r.Context().Done():
				fail("worker canceled before the fixture released it")
			}
			return
		}
		if len(users) == 0 {
			fail("missing parent prompt")
			return
		}
		last := req.Messages[len(req.Messages)-1]
		switch users[len(users)-1] {
		case task:
			if last.Role == "user" {
				_, _ = io.WriteString(w, subagentToolCallSSE(t, "spawn", "agent_spawn", map[string]any{"task": work}))
				return
			}
			var result struct {
				ID string `json:"run_id"`
			}
			if err := json.Unmarshal([]byte(last.Content), &result); err != nil || result.ID == "" {
				fail("spawn did not return its accepted ID")
				return
			}
			mu.Lock()
			id = result.ID
			mu.Unlock()
			_, _ = io.WriteString(w, subagentCompletionSSE("Correction fixture launched."))
		case correct:
			mu.Lock()
			run := id
			mu.Unlock()
			if last.Role == "user" {
				_, _ = io.WriteString(w, subagentToolCallSSE(t, "correct", "agent_send", map[string]any{"run_id": run, "text": correction}))
				return
			}
			if last.ToolCallID != "correct" || !strings.Contains(last.Content, `"command_id":2`) {
				fail("second correction did not return command ID 2")
				return
			}
			select {
			case <-releaseParent:
				_, _ = io.WriteString(w, subagentCompletionSSE("Second correction accepted."))
			case <-r.Context().Done():
				fail("parent cancelled before confirming the second correction")
			}
		case afterOff:
			if hasParentTools || guide {
				fail("disabled parent retained researcher tools or guidance")
				return
			}
			if last.Role == "user" {
				_, _ = io.WriteString(w, subagentToolCallSSE(t, "stale-spawn", "agent_spawn", map[string]any{"task": "Must not launch after disable."}))
				return
			}
			if last.ToolCallID != "stale-spawn" || !strings.Contains(last.Content, "not enabled") {
				fail("stale spawn did not fail as disabled")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Researcher tools absent."))
		case afterSwitch:
			if len(users) != 1 || hasParentTools || guide {
				fail("new session inherited the old transcript or researcher control")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("New session isolated."))
		default:
			fail("unexpected parent prompt")
		}
	})
	for _, done := range finish {
		t.Cleanup(done)
	}
	t.Cleanup(finishParent)
	subagentInteractiveProfile(t, dirs, server.URL)
	q := startSubagentInteractivePTY(t, binary, dirs, "--session-dir", dirs.session, "--deny-project", "--no-context-files", "--no-skills", "--no-mcp")
	q.prompt()
	q.write("/agents on\r")
	q.wait("not a workspace sandbox")
	q.write(task + "\r")
	q.wait("Correction fixture launched.")
	waitSubagentInteractiveEvent(t, held[0], "initial worker request")
	q.write("/agents send " + correction + "\r")
	q.wait("Correction 1: queued")
	finish[0]()
	waitSubagentInteractiveEvent(t, held[1], "worker request with one correction")
	q.wait("Correction 1: applied")
	q.write(correct + "\r")
	q.wait("Correction 2: queued")
	finishParent()
	q.wait("Second correction accepted.")
	finish[1]()
	waitSubagentInteractiveEvent(t, held[2], "worker request with both corrections")
	q.wait("Correction 2: applied")
	q.write("/agents off finish\r")
	q.wait("Researcher disabled")
	q.write("/quit\r")
	q.wait("before quitting")
	q.write("/new\r")
	q.wait("before switching sessions")
	q.write(afterOff + "\r")
	q.wait("Researcher tools absent.")
	finish[2]()
	q.wait("Researcher completed")
	q.write("/agents\r")
	q.waitScreen("Untrusted answer: Worker response.")
	// Switch with delegation enabled so the new session must clear both
	// the previous result and the permission to spawn researchers.
	q.write("/agents on parallel\r")
	q.waitScreen("Limit: 8")
	q.write("/new\r")
	q.prompt()
	q.write("/agents\r")
	q.wait("No researcher assignment")
	q.write(afterSwitch + "\r")
	q.wait("New session isolated.")
	q.write("/quit\r")
	q.finish()
}
