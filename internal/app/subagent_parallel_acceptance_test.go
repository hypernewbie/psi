//go:build acceptance && (unix || windows)

package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	parallelTaskA = "Hold the first assignment about research.txt."
	parallelTaskB = "Read the second assignment from research.txt."
)

type parallelModelRequest struct {
	task     string
	worker   bool
	users    []string
	messages []subagentAcceptanceMessage
	tools    []string
	spawn    *parallelToolParameters
}

func (r parallelModelRequest) toolNames() []string {
	return r.tools
}

type parallelToolParameters struct {
	Type                 string                          `json:"type"`
	Required             []string                        `json:"required"`
	AdditionalProperties bool                            `json:"additionalProperties"`
	Properties           map[string]parallelToolProperty `json:"properties"`
}

type parallelToolProperty struct {
	Type     string                `json:"type"`
	Enum     []string              `json:"enum"`
	Items    *parallelToolProperty `json:"items"`
	MinItems int                   `json:"minItems"`
	MaxItems int                   `json:"maxItems"`
}

func (r parallelModelRequest) last() subagentAcceptanceMessage {
	return r.messages[len(r.messages)-1]
}

func parallelModelFail(t *testing.T, w http.ResponseWriter, reason string) {
	t.Helper()
	t.Error(reason)
	http.Error(w, "unexpected request", http.StatusBadRequest)
}

func startParallelFixture(t *testing.T, dirs subagentAcceptanceDirs, release func(), serve func(http.ResponseWriter, *http.Request, parallelModelRequest), ptyArgs ...string) subagentInteractivePTY {
	t.Helper()
	var mu sync.Mutex
	type requestKey struct {
		worker       bool
		task, callID string
		users        int
	}
	seen := make(map[requestKey]bool)
	server := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		var request struct {
			Messages []subagentAcceptanceMessage
			Tools    []struct {
				Function struct {
					Name       string                 `json:"name"`
					Parameters parallelToolParameters `json:"parameters"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err != nil || json.Unmarshal(body, &request) != nil || r.Header.Get("Authorization") != "Bearer synthetic-host-secret" {
			parallelModelFail(t, w, "invalid model request")
			return
		}
		model := parallelModelRequest{messages: request.Messages}
		var waitAdvertised bool
		for _, tool := range request.Tools {
			model.tools = append(model.tools, tool.Function.Name)
			switch tool.Function.Name {
			case "agent_report":
				model.worker = true
			case "agent_spawn":
				parameters := tool.Function.Parameters
				model.spawn = &parameters
			case "agent_wait":
				ids := tool.Function.Parameters.Properties["run_ids"]
				if ids.MinItems != 1 || ids.MaxItems != 8 {
					parallelModelFail(t, w, "agent_wait must advertise one to eight IDs")
					return
				}
				waitAdvertised = true
			}
		}
		if waitAdvertised == model.worker {
			parallelModelFail(t, w, "only the parent should advertise agent_wait")
			return
		}
		for _, msg := range request.Messages {
			if msg.Role == "user" {
				model.users = append(model.users, msg.Content)
			}
		}
		if len(model.users) == 0 {
			parallelModelFail(t, w, "model request has no task")
			return
		}
		model.task = model.users[len(model.users)-1]
		if model.worker {
			model.task = model.users[0]
		}
		key := requestKey{model.worker, model.task, model.last().ToolCallID, len(model.users)}
		mu.Lock()
		duplicate := seen[key]
		seen[key] = true
		mu.Unlock()
		if duplicate {
			parallelModelFail(t, w, "repeated model request")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		serve(w, r, model)
	})
	t.Cleanup(release)
	subagentInteractiveProfile(t, dirs, server.URL)
	args := []string{"--session-dir", dirs.session, "--deny-project", "--no-context-files", "--no-skills", "--no-mcp"}
	args = append(args, ptyArgs...)
	q := startSubagentInteractivePTY(t, subagentAcceptanceBinary(t), dirs, args...)
	q.prompt()
	return q
}

func TestSubagentParallel(t *testing.T) {
	t.Run("single", func(t *testing.T) { testSubagentParallelOverlap(t, false) })
	t.Run("parallel", func(t *testing.T) { testSubagentParallelOverlap(t, true) })
	t.Run("capacity", testSubagentParallelCapacity)
}

func testSubagentParallelOverlap(t *testing.T, parallel bool) {
	const file = "research.txt"
	const marker = "PARALLEL_FILE_7182"
	const independent = "Answer while both workers are active."
	const waitAny = "Wait for the first result of these two researchers."
	const waitAll = "Wait for both researcher results."
	const inspect = "Inspect both researcher results."
	dirs := subagentAcceptanceSetup(t)
	writeAppFile(t, filepath.Join(dirs.work, file), marker)

	heldA, heldB, stoppedA := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblockA, unblockB := make(chan struct{}), make(chan struct{})
	releaseB := sync.OnceFunc(func() { close(unblockB) })
	release := sync.OnceFunc(func() { close(unblockA); releaseB() })
	spawn := map[string]string{
		parallelTaskA: subagentToolCallSSE(t, "spawn-a", "agent_spawn", map[string]any{"task": parallelTaskA}),
		parallelTaskB: subagentToolCallSSE(t, "spawn-b", "agent_spawn", map[string]any{"task": parallelTaskB}),
	}
	read := subagentToolCallSSE(t, "read-file", "read", map[string]any{"path": file})
	var mu sync.Mutex
	ids := make(map[string]string)
	requests := 0
	getID := func(task string) string {
		mu.Lock()
		defer mu.Unlock()
		return ids[task]
	}
	toolResponses := make(map[string]string)
	toolsReady := make(chan struct{})
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		want := 5 // Two spawn turns (two requests each) and only worker A.
		if parallel {
			want += 2 + 1 + 6 // B's read and answer, independent turn, two waits and inspection.
		}
		if requests != want {
			t.Errorf("model requests = %d, want %d", requests, want)
		}
	})
	q := startParallelFixture(t, dirs, release, func(w http.ResponseWriter, r *http.Request, request parallelModelRequest) {
		mu.Lock()
		requests++
		mu.Unlock()
		last := request.last()
		if request.worker {
			switch {
			case request.task == parallelTaskA && last.Role == "user":
				_, _ = io.WriteString(w, ": waiting for cancellation\n\n")
				w.(http.Flusher).Flush()
				close(heldA)
				select {
				case <-r.Context().Done():
					close(stoppedA)
				case <-unblockA:
				}
			case parallel && request.task == parallelTaskB && last.Role == "user":
				_, _ = io.WriteString(w, read)
			case parallel && request.task == parallelTaskB && last.ToolCallID == "read-file" && strings.Contains(last.Content, marker):
				_, _ = io.WriteString(w, ": waiting to finish\n\n")
				w.(http.Flusher).Flush()
				close(heldB)
				select {
				case <-unblockB:
					_, _ = io.WriteString(w, subagentCompletionSSE(marker+" found in "+file))
				case <-r.Context().Done():
					t.Error("B cancelled before its result was released")
				}
			default:
				parallelModelFail(t, w, "unexpected worker request or missing read marker")
			}
			return
		}
		switch {
		case spawn[request.task] != "" && last.Role == "user":
			_, _ = io.WriteString(w, spawn[request.task])
		case !parallel && request.task == parallelTaskB && last.ToolCallID == "spawn-b":
			if !strings.Contains(last.Content, "slot is occupied") {
				parallelModelFail(t, w, "second spawn did not fail at capacity")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Second rejected at capacity."))
		case request.task == parallelTaskA && last.ToolCallID == "spawn-a", request.task == parallelTaskB && last.ToolCallID == "spawn-b":
			var view subagentView
			if json.Unmarshal([]byte(last.Content), &view) != nil || !validSubagentID(view.ID) {
				parallelModelFail(t, w, "parent did not receive an accepted ID")
				return
			}
			mu.Lock()
			ids[request.task] = view.ID
			mu.Unlock()
			ack := "First accepted."
			if request.task == parallelTaskB {
				ack = "Second accepted."
			}
			_, _ = io.WriteString(w, subagentCompletionSSE(ack))
		case request.task == independent && last.Role == "user":
			_, _ = io.WriteString(w, subagentCompletionSSE("Independent answer."))
		case (request.task == waitAny || request.task == waitAll || request.task == inspect) && last.Role == "user":
			select {
			case <-toolsReady:
				_, _ = io.WriteString(w, toolResponses[request.task])
			default:
				parallelModelFail(t, w, "tool call requested before the fixture was ready")
			}
		case request.task == waitAny && last.ToolCallID == "wait-any", request.task == waitAll && last.ToolCallID == "wait-all":
			var result struct {
				Runs []subagentView `json:"runs"`
			}
			bStatus, ack := subagentRunning, "First outcome verified."
			if request.task == waitAll {
				bStatus, ack = subagentStatusCompleted, "Both outcomes verified."
			}
			if json.Unmarshal([]byte(last.Content), &result) != nil || len(result.Runs) != 2 ||
				result.Runs[0].ID != getID(parallelTaskA) || result.Runs[0].Status != subagentStatusCancelled ||
				result.Runs[1].ID != getID(parallelTaskB) || result.Runs[1].Status != bStatus || strings.Contains(last.Content, marker) {
				parallelModelFail(t, w, "wait returned incorrect statuses or exposed the worker's answer")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE(ack))
		case request.task == inspect && last.ToolCallID == "inspect-b":
			var a, b subagentView
			if json.Unmarshal([]byte(parallelToolResult(request, "inspect-a")), &a) != nil ||
				json.Unmarshal([]byte(parallelToolResult(request, "inspect-b")), &b) != nil {
				parallelModelFail(t, w, "invalid inspection for A or B")
				return
			}
			if a.ID != getID(parallelTaskA) || a.Status != subagentStatusCancelled || a.Answer != "" || b.ID != getID(parallelTaskB) || b.Status != subagentStatusCompleted || !strings.Contains(b.Answer, marker) {
				parallelModelFail(t, w, "inspection did not preserve the two distinct outcomes")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Both results verified."))
		default:
			parallelModelFail(t, w, "unexpected parent request")
		}
	})
	if parallel {
		q.write("/agents on parallel\r")
		q.wait("Parallel researchers enabled")
	} else {
		q.write("/agents on\r")
		q.waitScreen("Limit: 1")
		q.waitScreen("model charges")
		q.waitScreen("not a workspace sandbox")
	}
	q.write(parallelTaskA + "\r")
	q.wait("First accepted.")
	waitSubagentInteractiveEvent(t, heldA, "first worker request")
	q.write(parallelTaskB + "\r")
	if !parallel {
		q.wait("Second rejected at capacity.")
		q.write("/agents stop\r")
		q.waitScreen("Stop researcher?")
		q.write("/agents stop\r")
		waitSubagentInteractiveEvent(t, stoppedA, "first worker HTTP cancellation")
		q.wait("Researcher cancelled (" + getID(parallelTaskA) + ")")
		q.write("/quit\r")
		q.finish()
		return
	}
	q.wait("Second accepted.")
	waitSubagentInteractiveEvent(t, heldB, "second worker request after reading its file")
	a, b := getID(parallelTaskA), getID(parallelTaskB)
	if a == b {
		t.Fatal("both assignments received the same ID")
	}
	q.write("/agents\r")
	q.waitScreen("Researcher running (" + a + ")")
	q.waitScreen("Researcher running (" + b + ")")
	q.write(independent + "\r")
	q.wait("Independent answer.")
	// Exercise confirmation where echoing the full targeted command in
	// the hint would exceed the viewport. ConPTY has a fixed size here.
	if resizable, ok := q.(interface {
		resizeTo(*testing.T, int, int) int
	}); ok {
		resizable.resizeTo(t, 60, 40)
	}
	stop := "/agents " + a + " stop\r"
	q.write(stop)
	q.waitScreen("Stop researcher?")
	q.write("exit\r")
	q.waitScreen("Type quit or exit again to exit.")
	q.write(stop)
	q.waitScreen("Stop researcher?")
	q.write(stop)
	waitSubagentInteractiveEvent(t, stoppedA, "first worker HTTP cancellation")
	q.waitScreen("Researcher cancelled (" + a + ")")
	// A bare stop now resolves to B, but must not confirm a targeted stop.
	// Check B's state in the next tool result, not the earlier /agents rows.
	q.write("/agents " + b + " stop\r")
	q.waitScreen("Stop researcher?")
	toolResponses[waitAny] = subagentToolCallSSE(t, "wait-any", "agent_wait", map[string]any{"run_ids": []string{a, b}, "mode": "any"})
	toolResponses[waitAll] = subagentToolCallSSE(t, "wait-all", "agent_wait", map[string]any{"run_ids": []string{a, b}, "mode": "all"})
	toolResponses[inspect] = subagentToolBatchRawSSE(t,
		subagentTestCall{"inspect-a", "agent_inspect", `{"run_id":"` + a + `"}`},
		subagentTestCall{"inspect-b", "agent_inspect", `{"run_id":"` + b + `"}`},
	)
	close(toolsReady)
	q.write("/agents stop\r" + waitAny + "\r")
	q.wait("First outcome verified.")
	q.write(waitAll + "\r")
	q.waitScreen("agent_wait  summary unavailable · running")
	releaseB()
	q.wait("Both outcomes verified.")
	q.waitScreen("Researcher completed (" + b + ")")
	q.write("/agents " + b + "\r")
	q.waitScreen("Untrusted answer: " + marker)
	q.write(inspect + "\r")
	q.wait("Both results verified.")
	q.write("/quit\r")
	q.finish()
}

func testSubagentParallelCapacity(t *testing.T) {
	const batch = "Launch eight simultaneous researchers."
	const overflow = "Try an extra researcher."
	const replace = "Replace the failed researcher."
	const inspect = "Check all eight active researchers."
	const correction = "Check  the second input."
	const failure, corrected, replacement = 0, 1, subagentParallelLimit
	var tasks [subagentParallelLimit + 1]string
	var held [len(tasks)]chan struct{}
	var cancelled [len(tasks)]chan struct{}
	var calls [len(tasks)]int
	var ids [len(tasks)]string
	var mu sync.Mutex
	spawnCalls := make([]subagentTestCall, 0, len(tasks))
	for i := range tasks {
		tasks[i] = fmt.Sprintf("Research capacity task %d.", i)
		held[i], cancelled[i] = make(chan struct{}), make(chan struct{}, 1)
		spawnCalls = append(spawnCalls, subagentTestCall{
			fmt.Sprintf("capacity-spawn-%d", i), "agent_spawn", fmt.Sprintf(`{"task":%q}`, tasks[i]),
		})
	}
	failWorker, replyToCorrected, nextCorrected := make(chan struct{}), make(chan struct{}), make(chan struct{})
	finishFixture := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(finishFixture) })
	batchSSE := subagentToolBatchRawSSE(t, spawnCalls[:subagentParallelLimit]...)
	replacementSSE := subagentToolBatchRawSSE(t, spawnCalls[replacement])
	overflowSSE := subagentToolCallSSE(t, "overflow", "agent_spawn", map[string]any{"task": "This task must not reach the worker endpoint."})
	inspectReady := make(chan struct{})
	var inspectSSE string
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for i, count := range calls {
			want := 1
			if i == corrected {
				want = 2
			}
			if count != want {
				t.Errorf("worker %d submitted %d requests; want %d", i, count, want)
			}
		}
	})
	q := startParallelFixture(t, subagentAcceptanceSetup(t), unblock, func(w http.ResponseWriter, r *http.Request, request parallelModelRequest) {
		fail := func(reason string) { parallelModelFail(t, w, reason) }
		last := request.last()
		if request.worker {
			i := slices.Index(tasks[:], request.task)
			if i < 0 || last.Role != "user" {
				fail("unexpected capacity worker request")
				return
			}
			mu.Lock()
			calls[i]++
			mu.Unlock()
			switch {
			case len(request.users) == 1:
				close(held[i])
				if i == failure {
					select {
					case <-failWorker:
						conn, _, err := w.(http.Hijacker).Hijack()
						if err != nil {
							fail("could not disconnect the failed worker")
							return
						}
						_ = conn.Close()
					case <-r.Context().Done():
						t.Error("failure target cancelled before disconnect")
					case <-finishFixture:
					}
					return
				}
				if i == corrected {
					select {
					case <-replyToCorrected:
						_, _ = io.WriteString(w, subagentCompletionSSE("Initial research response."))
					case <-r.Context().Done():
						t.Error("correction target cancelled before the queued input was released")
					case <-finishFixture:
					}
					return
				}
			case i == corrected && len(request.users) == 2 && request.users[1] == correction:
				close(nextCorrected)
			default:
				fail("worker received unexpected or repeated correction input")
				return
			}
			select {
			case <-r.Context().Done():
				cancelled[i] <- struct{}{}
			case <-finishFixture:
			}
			return
		}
		switch request.task {
		case batch, replace:
			start, end := 0, subagentParallelLimit
			if request.task == replace {
				start, end = replacement, len(tasks)
			}
			if last.Role == "user" {
				sse := batchSSE
				if request.task == replace {
					sse = replacementSSE
				}
				_, _ = io.WriteString(w, sse)
				return
			}
			var accepted [len(tasks)]string
			for i := start; i < end; i++ {
				var view subagentView
				if json.Unmarshal([]byte(parallelToolResult(request, spawnCalls[i].id)), &view) != nil || !validSubagentID(view.ID) {
					fail("capacity spawn did not return the accepted run ID")
					return
				}
				accepted[i] = view.ID
			}
			mu.Lock()
			copy(ids[start:end], accepted[start:end])
			mu.Unlock()
			ack := "Eight accepted."
			if request.task == replace {
				ack = "Replacement accepted."
			}
			_, _ = io.WriteString(w, subagentCompletionSSE(ack))
		case overflow:
			if last.Role == "user" {
				_, _ = io.WriteString(w, overflowSSE)
			} else if last.ToolCallID == "overflow" && strings.Contains(last.Content, "slots are occupied") {
				_, _ = io.WriteString(w, subagentCompletionSSE("Ninth rejected at capacity."))
			} else {
				fail("ninth spawn did not fail at capacity")
			}
		case inspect:
			select {
			case <-inspectReady:
			default:
				fail("inspection requested before the fixture was ready")
				return
			}
			if last.Role == "user" {
				_, _ = io.WriteString(w, inspectSSE)
				return
			}
			mu.Lock()
			wantIDs := ids
			mu.Unlock()
			var failed subagentView
			if json.Unmarshal([]byte(parallelToolResult(request, "capacity-inspect-0")), &failed) != nil || failed.ID != wantIDs[failure] || failed.Status != subagentStatusFailed || failed.Answer != "" {
				fail("disconnected worker did not retain a failed result without an answer")
				return
			}
			for i := 1; i < len(tasks); i++ {
				var view subagentView
				if json.Unmarshal([]byte(parallelToolResult(request, fmt.Sprintf("capacity-inspect-%d", i))), &view) != nil || view.ID != wantIDs[i] || view.Status != subagentRunning || (view.Correction != nil) != (i == corrected) {
					fail("inspect returned the wrong active worker or correction receipt")
					return
				}
				if i == corrected && (view.Correction.Command != 1 || view.Correction.State != subagentCorrectionApplied) {
					fail("target correction was not applied exactly once")
					return
				}
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Eight active results verified."))
		default:
			fail("unexpected capacity parent request")
		}
	})
	q.write("/agents on parallel\r")
	q.waitScreen("Limit: 8")
	q.waitScreen("model charges")
	q.waitScreen("not a workspace sandbox")
	q.write(batch + "\r")
	q.wait("Eight accepted.")
	for i := range subagentParallelLimit {
		waitSubagentInteractiveEvent(t, held[i], tasks[i])
	}
	mu.Lock()
	runs := ids
	mu.Unlock()
	unique := make(map[string]bool)
	for _, id := range runs[:subagentParallelLimit] {
		if !validSubagentID(id) || unique[id] {
			t.Fatalf("expected eight distinct run IDs, got %v", runs)
		}
		unique[id] = true
	}
	q.write(overflow + "\r")
	q.wait("Ninth rejected at capacity.")
	q.write("/agents send ambiguous correction\r")
	q.wait("use /agents <id> send")
	q.write("/agents stop\r")
	q.wait("use /agents <id> stop")
	stop := "/agents " + runs[failure] + " stop\r"
	q.write(stop)
	q.waitScreen("Stop researcher?")
	close(failWorker)
	q.waitScreen("Researcher failed (" + runs[failure] + ")")
	q.write(stop)
	q.wait("No running researcher with that ID.")
	q.write("/agents\r")
	for _, id := range runs[1:subagentParallelLimit] {
		q.waitScreen("Researcher running (" + id + ")")
	}
	q.write(replace + "\r")
	q.wait("Replacement accepted.")
	waitSubagentInteractiveEvent(t, held[replacement], tasks[replacement])
	mu.Lock()
	runs = ids
	mu.Unlock()
	if unique[runs[replacement]] {
		t.Fatal("replacement reused a run ID")
	}
	q.write("/agents " + runs[corrected] + " send " + correction + "\r")
	q.waitScreen("Correction 1: queued (" + runs[corrected] + ")")
	close(replyToCorrected)
	waitSubagentInteractiveEvent(t, nextCorrected, "corrected worker's second request")
	q.waitScreen("Correction 1: applied (" + runs[corrected] + ")")
	inspectCalls := make([]subagentTestCall, 0, len(tasks))
	for i := range tasks {
		inspectCalls = append(inspectCalls, subagentTestCall{fmt.Sprintf("capacity-inspect-%d", i), "agent_inspect", fmt.Sprintf(`{"run_id":%q}`, runs[i])})
	}
	inspectSSE = subagentToolBatchRawSSE(t, inspectCalls...)
	close(inspectReady)
	q.write(inspect + "\r")
	q.wait("Eight active results verified.")
	for i := 1; i < len(tasks); i++ {
		select {
		case <-cancelled[i]:
			t.Fatalf("worker %d cancelled before /agents off cancel", i)
		default:
		}
	}
	q.write("/agents off cancel\r")
	for i := 1; i < len(tasks); i++ {
		waitSubagentInteractiveEvent(t, cancelled[i], "HTTP cancellation of "+tasks[i])
	}
	for _, id := range runs[1:] {
		q.waitScreen("Researcher cancelled (" + id + ")")
	}
	q.write("/quit\r")
	q.finish()
}

func parallelToolResult(request parallelModelRequest, id string) string {
	for _, message := range request.messages {
		if message.Role == "tool" && message.ToolCallID == id {
			return message.Content
		}
	}
	return ""
}
