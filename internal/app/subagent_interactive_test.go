//go:build acceptance && (unix || windows)

package app

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type subagentInteractivePTY interface {
	prompt()
	write(string)
	wait(string)
	waitScreen(string)
	finish()
}

func TestSubagentInteractive(t *testing.T) {
	binary := subagentAcceptanceBinary(t)
	dirs := subagentAcceptanceSetup(t)
	const file = "research-fixture.txt"
	const marker = "RESEARCH_FILE_7128"
	const first = "Read research-fixture.txt and cite it."
	const second = "Hold this assignment about research-fixture.txt."
	const third = "Check research-fixture.txt again."
	const independent = "Answer an independent question."
	const inspect = "Inspect the first assignment."
	const wait = "Wait for the first assignment."
	const waitSteer = "Wait while I prepare a parent correction."
	const parentSteer = "Please answer this parent correction once."
	const checkPending = "Check the first assignment without waiting."
	const fourth = "Hold this assignment for the parent stop tool."
	const fifth = "Hold this assignment until delegation is disabled."
	const stopTools = "Wait for and stop the fourth assignment."
	const finding = "I finished the first file read."
	const excludedContext = "This instruction must not reach a model when context files are disabled."
	writeAppFile(t, filepath.Join(dirs.agentDir, "AGENTS.md"), excludedContext)
	writeAppFile(t, filepath.Join(dirs.work, file), marker)

	release, releaseThird, held, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	toolHeld, toolStopped := make(chan struct{}), make(chan struct{})
	offHeld, offStopped := make(chan struct{}), make(chan struct{})
	var releaseOnce, releaseThirdOnce sync.Once
	releaseReuse := func() { releaseThirdOnce.Do(func() { close(releaseThird) }) }
	releaseAnswer := func() { releaseOnce.Do(func() { close(release) }) }
	var mu sync.Mutex
	seen := make(map[string]bool)
	ids := make(map[string]string)
	readSSE := subagentToolCallSSE(t, "read-fixture", "read", map[string]any{"path": file})
	reportSSE := subagentToolCallSSE(t, "report-fixture", "agent_report", map[string]any{"text": finding})
	spawnSSE := make(map[string]string)
	for _, task := range []string{first, second, third, fourth, fifth} {
		spawnSSE[task] = subagentToolCallSSE(t, "spawn-test", "agent_spawn", map[string]any{"task": task})
	}
	server := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
		fail := func(reason string) {
			t.Error(reason)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
		if r.Header.Get("Authorization") != "Bearer synthetic-host-secret" {
			fail("host did not authenticate the model request")
			return
		}
		var req struct {
			Messages []subagentAcceptanceMessage
			Tools    []struct{ Function struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			fail("invalid model request")
			return
		}
		toolNames := make(map[string]bool)
		for _, tool := range req.Tools {
			toolNames[tool.Function.Name] = true
		}
		worker := toolNames["agent_report"]
		if worker && (len(toolNames) != 2 || !toolNames["read"]) {
			fail("worker did not have exactly read and agent_report")
			return
		}
		if !worker && (!toolNames["agent_spawn"] || !toolNames["agent_inspect"]) {
			fail("enabled parent lacks delegation tools")
			return
		}
		var task string
		userMessages := 0
		for _, msg := range req.Messages {
			if strings.Contains(msg.Content, excludedContext) {
				fail("--no-context-files did not exclude approved instructions")
				return
			}
			if msg.Role == "user" {
				task = msg.Content
				userMessages++
			}
			if strings.Contains(msg.Content, "synthetic-host-secret") {
				fail("model context contains the synthetic key")
				return
			}
		}
		if worker && userMessages != 1 {
			fail("worker received more than its assignment")
			return
		}
		if task == "" {
			fail("model request has no user task")
			return
		}
		last := req.Messages[len(req.Messages)-1]
		key := task + ":" + last.ToolCallID
		if worker {
			key = "worker:" + key
		}
		mu.Lock()
		duplicate := seen[key]
		seen[key] = true
		mu.Unlock()
		if duplicate {
			fail("unexpected repeated model request")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if worker {
			switch {
			case task == first && last.Role == "user":
				_, _ = io.WriteString(w, readSSE)
			case task == first && last.ToolCallID == "read-fixture" && strings.Contains(last.Content, marker):
				_, _ = io.WriteString(w, reportSSE)
			case task == first && last.ToolCallID == "report-fixture":
				select {
				case <-release:
					_, _ = io.WriteString(w, subagentCompletionSSE(marker+" found in "+file))
				case <-r.Context().Done():
					t.Error("first researcher was cancelled before release")
				}
			case task == second && last.Role == "user":
				_, _ = io.WriteString(w, ": waiting for the next event\n\n")
				w.(http.Flusher).Flush()
				close(held)
				<-r.Context().Done()
				close(stopped)
			case task == fourth && last.Role == "user", task == fifth && last.Role == "user":
				started, stopped := toolHeld, toolStopped
				if task == fifth {
					started, stopped = offHeld, offStopped
				}
				_, _ = io.WriteString(w, ": waiting for cancellation\n\n")
				w.(http.Flusher).Flush()
				close(started)
				<-r.Context().Done()
				close(stopped)
			case task == third && last.Role == "user":
				select {
				case <-releaseThird:
					_, _ = io.WriteString(w, subagentCompletionSSE("Reuse researcher finished."))
				case <-r.Context().Done():
					t.Error("reuse researcher was cancelled before release")
				}
			default:
				fail("unexpected researcher request, or fixture read result missing")
			}
			return
		}
		switch {
		case spawnSSE[task] != "" && last.Role == "user":
			_, _ = io.WriteString(w, spawnSSE[task])
		case spawnSSE[task] != "" && last.ToolCallID == "spawn-test":
			var result struct {
				RunID string `json:"run_id"`
			}
			if err := json.Unmarshal([]byte(last.Content), &result); err != nil || result.RunID == "" {
				fail("parent did not receive an accepted run ID")
				return
			}
			mu.Lock()
			ids[task] = result.RunID
			mu.Unlock()
			_, _ = io.WriteString(w, subagentCompletionSSE(map[string]string{first: "First launched.", second: "Second launched.", third: "Third launched.", fourth: "Fourth launched.", fifth: "Fifth launched."}[task]))
		case task == independent && last.Role == "user":
			_, _ = io.WriteString(w, subagentCompletionSSE("Independent answer."))
		case task == checkPending && last.Role == "user":
			mu.Lock()
			id := ids[first]
			mu.Unlock()
			_, _ = io.WriteString(w, subagentToolCallSSE(t, "check-pending", "agent_wait", map[string]any{"run_ids": []string{id}, "mode": "any", "timeout_ms": 0}))
		case task == checkPending && last.ToolCallID == "check-pending":
			if !strings.Contains(last.Content, `"pending_reason":"timeout"`) || !strings.Contains(last.Content, `"status":"running"`) {
				fail("zero timeout did not report a pending run")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Assignment still running."))
		case task == waitSteer && last.Role == "user":
			mu.Lock()
			id := ids[first]
			mu.Unlock()
			_, _ = io.WriteString(w, subagentToolCallSSE(t, "wait-steer", "agent_wait", map[string]any{"run_ids": []string{id}, "mode": "any"}))
		case task == parentSteer && last.Role == "user":
			steers, interrupted := 0, false
			for _, message := range req.Messages {
				if message.Role == "user" && message.Content == parentSteer {
					steers++
				}
				if message.ToolCallID == "wait-steer" && strings.Contains(message.Content, `"pending_reason":"parent steering"`) {
					interrupted = true
				}
			}
			if steers != 1 || !interrupted {
				fail("steering did not interrupt wait and reach the parent once")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Parent steering delivered."))
		case task == wait && last.Role == "user":
			mu.Lock()
			id := ids[first]
			mu.Unlock()
			_, _ = io.WriteString(w, subagentToolCallSSE(t, "wait-first", "agent_wait", map[string]any{"run_ids": []string{id}, "mode": "all"}))
		case task == wait && last.ToolCallID == "wait-first":
			if !strings.Contains(last.Content, marker) || !strings.Contains(last.Content, `"status":"completed"`) {
				fail("ordinary wait did not return the completed assignment")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Wait returned the answer."))
		case task == stopTools && last.Role == "user":
			mu.Lock()
			id := ids[fourth]
			mu.Unlock()
			_, _ = io.WriteString(w, subagentToolBatchRawSSE(t,
				subagentTestCall{"wait-stop", "agent_wait", `{"run_ids":["` + id + `"],"mode":"any"}`},
				subagentTestCall{"request-stop", "agent_stop", `{"run_id":"` + id + `"}`},
			))
		case task == stopTools && last.ToolCallID == "request-stop":
			pending := req.Messages[len(req.Messages)-2]
			if pending.ToolCallID != "wait-stop" || !strings.Contains(pending.Content, `"status":"cancelled"`) || !strings.Contains(last.Content, `"status":"stopping"`) {
				fail("stop could not settle an earlier simultaneous wait")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Wait and stop settled."))
		case task == inspect && last.Role == "user":
			mu.Lock()
			id := ids[first]
			mu.Unlock()
			_, _ = io.WriteString(w, subagentToolCallSSE(t, "inspect-test", "agent_inspect", map[string]any{"run_id": id}))
		case task == inspect && last.ToolCallID == "inspect-test":
			mu.Lock()
			id := ids[first]
			mu.Unlock()
			for _, want := range []string{id, marker, file, "untrusted"} {
				if !strings.Contains(last.Content, want) {
					fail("inspection result missing attribution, citation or data warning")
					return
				}
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Inspection verified."))
		default:
			fail("unexpected parent request")
		}
	})
	t.Cleanup(releaseAnswer)
	t.Cleanup(releaseReuse)
	subagentInteractiveProfile(t, dirs, server.URL)

	q := startSubagentInteractivePTY(t, binary, dirs, "--session-dir", dirs.session, "--deny-project", "--no-context-files", "--no-skills", "--no-mcp")
	q.prompt()
	q.write("/agents on\r")
	q.wait("not a workspace sandbox")
	q.write(first + "\r")
	q.wait("First launched.")
	q.write(independent + "\r")
	q.wait("Independent answer.")
	q.write("/agents\r")
	q.waitScreen(finding)
	q.write(checkPending + "\r")
	q.wait("Assignment still running.")
	q.write(waitSteer + "\r")
	q.waitScreen("agent_wait  summary unavailable · running")
	q.write(parentSteer + "\r")
	q.wait("Parent steering delivered.")
	q.write(wait + "\r")
	q.wait("agent_wait")
	releaseAnswer()
	q.wait("Wait returned the answer.")
	q.write(inspect + "\r")
	q.wait("Inspection verified.")
	q.write(second + "\r")
	q.wait("Second launched.")
	waitSubagentInteractiveEvent(t, held, "worker HTTP request")
	q.write("/agents stop\r")
	q.waitScreen("Stop researcher?")
	q.write("/agents stop\r")
	waitSubagentInteractiveEvent(t, stopped, "worker HTTP cancellation")
	q.wait("Researcher cancelled")
	q.write(third + "\r")
	q.wait("Third launched.")
	mu.Lock()
	thirdID := ids[third]
	mu.Unlock()
	releaseReuse()
	q.wait("Researcher completed (" + thirdID + ")")
	q.write("/agents\r")
	q.waitScreen("Reuse researcher finished.")
	q.write(fourth + "\r")
	q.wait("Fourth launched.")
	waitSubagentInteractiveEvent(t, toolHeld, "worker request for the stop tool")
	q.write(stopTools + "\r")
	q.wait("Wait and stop settled.")
	waitSubagentInteractiveEvent(t, toolStopped, "worker request cancelled by the stop tool")
	q.write(fifth + "\r")
	q.wait("Fifth launched.")
	waitSubagentInteractiveEvent(t, offHeld, "worker request before disable")
	mu.Lock()
	fifthID := ids[fifth]
	mu.Unlock()
	q.write("/agents off cancel\r")
	waitSubagentInteractiveEvent(t, offStopped, "worker request cancelled by disable")
	q.wait("Researcher cancelled (" + fifthID + ")")
	q.write("/quit\r")
	q.finish()

	mu.Lock()
	for _, pair := range [][2]string{{first, second}, {first, third}, {second, third}} {
		if ids[pair[0]] == ids[pair[1]] {
			t.Error("researcher assignment reused a run ID")
		}
	}
	mu.Unlock()
	var transcripts int
	err := filepath.WalkDir(dirs.session, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return err
		}
		transcripts++
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, want := range []string{"spawn-test", "inspect-test", marker} {
			if !strings.Contains(string(data), want) {
				t.Errorf("parent transcript omitted %q", want)
			}
		}
		for _, forbidden := range []string{"report-fixture", "read-fixture", "synthetic-host-secret"} {
			if strings.Contains(string(data), forbidden) {
				t.Errorf("parent transcript saved worker-private material %q", forbidden)
			}
		}
		return nil
	})
	if err != nil || transcripts != 1 {
		t.Fatalf("expected only the parent transcript, got %d (%v)", transcripts, err)
	}
}

func subagentInteractiveProfile(t *testing.T, dirs subagentAcceptanceDirs, endpoint string) {
	t.Helper()
	writeAppFile(t, filepath.Join(dirs.agentDir, "settings.json"), `{"defaultProvider":"local-openai","defaultModel":"researcher-test","defaultTools":["read"],"compaction":{"enabled":false},"showThinking":false}`)
	writeAppFile(t, filepath.Join(dirs.agentDir, "auth.json"), `{"local-openai":{"type":"api_key","key":"synthetic-host-secret"}}`)
	writeAppFile(t, filepath.Join(dirs.agentDir, "models.json"), `{"providers":{"local-openai":{"api":"openai-completions","apiKey":"synthetic-host-secret","baseUrl":"`+endpoint+`/v1","models":[{"id":"researcher-test","contextWindow":32000,"maxTokens":4096}]}}}`)
}

func waitSubagentInteractiveEvent(t *testing.T, event <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(8 * time.Second):
		t.Fatalf("did not observe %s", name)
	}
}
