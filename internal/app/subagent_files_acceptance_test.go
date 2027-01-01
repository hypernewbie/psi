//go:build acceptance && (unix || windows)

package app

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestSubagentFiles(t *testing.T) {
	t.Run("edit", testSubagentFilesEdit)
	t.Run("read-only single", func(t *testing.T) { testSubagentFilesReadOnly(t, "/agents on", "Researcher enabled", "Limit: 1") })
	t.Run("read-only parallel", func(t *testing.T) {
		testSubagentFilesReadOnly(t, "/agents on parallel", "Parallel researchers enabled", "Limit: 8")
	})
	t.Run("omitted tools", testSubagentFilesOmittedTools)
	t.Run("empty grant", testSubagentFilesEmptyGrant)
	t.Run("parallel downgrade", testSubagentFilesParallelDowngrade)
	t.Run("edit errors", testSubagentFilesEditErrors)
	t.Run("premature stream", testSubagentFilesPrematureStream)
	t.Run("503 no replay", testSubagentFilesNoReplayAfter503)
	t.Run("stop after edit", testSubagentFilesStopAfterEdit)
}

func testSubagentFilesEdit(t *testing.T) {
	const file = "note.txt"
	const alpha, beta = "alpha", "beta"
	const prompt = "Ask the file researcher to edit note.txt."
	const waitPrompt = "Wait for the file edit to finish."
	const task = "Edit note.txt from alpha to beta."
	dirs := subagentAcceptanceSetup(t)
	writeAppFile(t, filepath.Join(dirs.work, file), alpha)
	writeMarker := "forbidden-write-note.txt"
	shellMarker := "forbidden-shell-note.txt"

	spawnSSE := subagentToolCallSSE(t, "spawn-edit", "agent_spawn", map[string]any{
		"task": task, "tools": []string{"read", "edit"},
	})
	workerBatch := subagentToolBatchRawSSE(t,
		subagentTestCall{"edit-note", "edit", `{"path":"note.txt","edits":[{"oldText":"alpha","newText":"beta"}]}`},
		subagentTestCall{"forbidden-write", "write", `{"path":"` + writeMarker + `","content":"WRITE_MARKER_7421"}`},
		subagentTestCall{"forbidden-bash", "bash", `{"command":"printf SHELL_MARKER_7421 > ` + shellMarker + `"}`},
	)
	workerFinal := subagentCompletionSSE("Edited note.txt from alpha to beta.")

	var mu sync.Mutex
	parentRequests, workerRequests := 0, 0
	runID := ""
	completed := false
	t.Cleanup(func() {
		if !completed {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if parentRequests != 4 || workerRequests != 2 {
			t.Errorf("model requests: parent=%d worker=%d, want 4 and 2", parentRequests, workerRequests)
		}
	})
	waitSSE := make(chan string, 1)
	release := sync.OnceFunc(func() {})
	q := startParallelFixture(t, dirs, release, func(w http.ResponseWriter, r *http.Request, request parallelModelRequest) {
		fail := func(reason string) { parallelModelFail(t, w, reason) }
		last := request.last()
		if request.worker {
			mu.Lock()
			workerRequests++
			mu.Unlock()
			if request.task != task {
				fail("worker received the wrong task")
				return
			}
			if got := request.toolNames(); !slices.Equal(got, []string{"read", "edit", "agent_report"}) {
				fail("worker advertised the wrong tools")
				return
			}
			switch {
			case last.Role == "user":
				if len(request.users) != 1 {
					fail("worker received more than its assignment")
					return
				}
				foundExecutor := false
				for _, message := range request.messages {
					if message.Role == "system" && strings.Contains(message.Content, `<role name="executor">`) {
						foundExecutor = true
					}
				}
				if !foundExecutor {
					fail("worker did not receive the executor role")
					return
				}
				_, _ = io.WriteString(w, workerBatch)
			case last.Role == "tool":
				if got := parallelToolResult(request, "edit-note"); !strings.Contains(got, "Successfully edited note.txt") || strings.Contains(got, "not enabled") {
					fail("edit did not succeed")
					return
				}
				for _, id := range []string{"forbidden-write", "forbidden-bash"} {
					if got := parallelToolResult(request, id); got != "Tool is not enabled in this session" {
						fail("forbidden tool was not disabled")
						return
					}
				}
				_, _ = io.WriteString(w, workerFinal)
			default:
				fail("unexpected worker request")
			}
			return
		}
		mu.Lock()
		parentRequests++
		mu.Unlock()
		switch {
		case request.task == prompt && last.Role == "user":
			if len(request.users) != 1 {
				fail("parent prompt missing")
				return
			}
			if reason := subagentSpawnSchemaError(request, true, []string{"read", "edit", "write"}); reason != "" {
				fail(reason)
				return
			}
			_, _ = io.WriteString(w, spawnSSE)
		case request.task == prompt && last.Role == "tool" && last.ToolCallID == "spawn-edit":
			var view subagentView
			if json.Unmarshal([]byte(last.Content), &view) != nil || !validSubagentID(view.ID) {
				fail("spawn did not return an ID")
				return
			}
			mu.Lock()
			runID = view.ID
			mu.Unlock()
			_, _ = io.WriteString(w, subagentCompletionSSE("Spawn accepted."))
		case request.task == waitPrompt && last.Role == "user":
			writeSubagentWaitSSE(w, r, waitSSE)
		case request.task == waitPrompt && last.Role == "tool" && last.ToolCallID == "wait-file":
			var result struct {
				ID     string `json:"run_id"`
				Status string `json:"status"`
			}
			mu.Lock()
			wantID := runID
			mu.Unlock()
			if json.Unmarshal([]byte(last.Content), &result) != nil || result.ID != wantID || result.Status != subagentStatusCompleted {
				fail("wait did not report the completed edit")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Wait complete."))
		default:
			fail("unexpected parent request")
		}
	}, "--tools", "read,edit,write")

	q.write("/agents on files\r")
	q.wait("File researchers enabled")
	q.wait("Limit: 1")
	q.wait("Allowed tools: read, edit,")
	q.wait("write.")
	q.wait("model charges")
	q.wait("not a workspace sandbox")
	q.wait("interrupted write")

	q.write(prompt + "\r")
	q.wait("Spawn accepted.")
	mu.Lock()
	id := runID
	mu.Unlock()
	if !validSubagentID(id) {
		t.Fatal("spawn result did not provide a run ID")
	}
	waitSSE <- subagentToolCallSSE(t, "wait-file", "agent_wait", map[string]any{"run_ids": []string{id}, "mode": "all"})
	q.write(waitPrompt + "\r")
	q.wait("Wait complete.")

	contents, err := os.ReadFile(filepath.Join(dirs.work, file))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != beta {
		t.Fatalf("note.txt = %q, want %q", contents, beta)
	}
	for _, marker := range []string{writeMarker, shellMarker} {
		if _, err := os.Stat(filepath.Join(dirs.work, marker)); !os.IsNotExist(err) {
			t.Fatalf("forbidden call produced %s: %v", marker, err)
		}
	}

	q.write("/agents " + id + "\r")
	q.waitScreen("Grant: read, edit")
	q.write("/quit\r")
	q.finish()
	completed = true
}

func testSubagentFilesReadOnly(t *testing.T, command, notice, limit string) {
	const file = "note.txt"
	const alpha, beta = "alpha", "beta"
	const prompt = "Ask the researcher to try editing note.txt."
	const waitPrompt = "Wait for the read-only edit attempt to finish."
	const task = "Attempt to edit note.txt from alpha to beta."
	dirs := subagentAcceptanceSetup(t)
	writeAppFile(t, filepath.Join(dirs.work, file), alpha)

	spawnSSE := subagentToolCallSSE(t, "spawn-readonly", "agent_spawn", map[string]any{"task": task})
	workerBatch := subagentToolBatchRawSSE(t,
		subagentTestCall{"forbidden-edit", "edit", `{"path":"note.txt","edits":[{"oldText":"alpha","newText":"beta"}]}`},
	)
	workerFinal := subagentCompletionSSE("The edit tool is unavailable.")

	var mu sync.Mutex
	parentRequests, workerRequests := 0, 0
	runID := ""
	completed := false
	t.Cleanup(func() {
		if !completed {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if parentRequests != 4 || workerRequests != 2 {
			t.Errorf("model requests: parent=%d worker=%d, want 4 and 2", parentRequests, workerRequests)
		}
	})
	waitSSE := make(chan string, 1)
	q := startParallelFixture(t, dirs, sync.OnceFunc(func() {}), func(w http.ResponseWriter, r *http.Request, request parallelModelRequest) {
		fail := func(reason string) { parallelModelFail(t, w, reason) }
		last := request.last()
		if request.worker {
			mu.Lock()
			workerRequests++
			mu.Unlock()
			if request.task != task {
				fail("worker received the wrong task")
				return
			}
			if got := request.toolNames(); !slices.Equal(got, []string{"read", "agent_report"}) {
				fail("read-only worker advertised the wrong tools")
				return
			}
			switch {
			case last.Role == "user":
				if len(request.users) != 1 {
					fail("worker received more than its assignment")
					return
				}
				_, _ = io.WriteString(w, workerBatch)
			case last.Role == "tool" && last.ToolCallID == "forbidden-edit":
				if got := parallelToolResult(request, "forbidden-edit"); got != "Tool is not enabled in this session" {
					fail("read-only worker was allowed to edit")
					return
				}
				_, _ = io.WriteString(w, workerFinal)
			default:
				fail("unexpected worker request")
			}
			return
		}
		mu.Lock()
		parentRequests++
		mu.Unlock()
		if reason := subagentSpawnSchemaError(request, false, nil); reason != "" {
			fail(reason)
			return
		}
		switch {
		case request.task == prompt && last.Role == "user":
			_, _ = io.WriteString(w, spawnSSE)
		case request.task == prompt && last.Role == "tool" && last.ToolCallID == "spawn-readonly":
			var view subagentView
			if json.Unmarshal([]byte(last.Content), &view) != nil || !validSubagentID(view.ID) {
				fail("spawn did not return an ID")
				return
			}
			mu.Lock()
			runID = view.ID
			mu.Unlock()
			_, _ = io.WriteString(w, subagentCompletionSSE("Spawn accepted."))
		case request.task == waitPrompt && last.Role == "user":
			writeSubagentWaitSSE(w, r, waitSSE)
		case request.task == waitPrompt && last.Role == "tool" && last.ToolCallID == "wait-file":
			var result struct {
				ID     string `json:"run_id"`
				Status string `json:"status"`
			}
			mu.Lock()
			wantID := runID
			mu.Unlock()
			if json.Unmarshal([]byte(last.Content), &result) != nil || result.ID != wantID || result.Status != subagentStatusCompleted {
				fail("wait did not report the completed read-only run")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Wait complete."))
		default:
			fail("unexpected parent request")
		}
	}, "--tools", "read,edit,write")

	q.write(command + "\r")
	q.wait(notice)
	q.wait(limit)

	q.write(prompt + "\r")
	q.wait("Spawn accepted.")
	mu.Lock()
	id := runID
	mu.Unlock()
	if !validSubagentID(id) {
		t.Fatal("spawn result did not provide a run ID")
	}
	waitSSE <- subagentToolCallSSE(t, "wait-file", "agent_wait", map[string]any{"run_ids": []string{id}, "mode": "all"})
	q.write(waitPrompt + "\r")
	q.wait("Wait complete.")

	contents, err := os.ReadFile(filepath.Join(dirs.work, file))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != alpha {
		t.Fatalf("read-only edit changed note.txt to %q, want %q", contents, alpha)
	}
	q.write("/agents " + id + "\r")
	q.waitScreen("Grant: read")
	q.write("/quit\r")
	q.finish()
	completed = true
}

func writeSubagentWaitSSE(w http.ResponseWriter, r *http.Request, chunk <-chan string) {
	select {
	case sse := <-chunk:
		_, _ = io.WriteString(w, sse)
	case <-r.Context().Done():
	}
}

func subagentSpawnSchemaError(request parallelModelRequest, files bool, allowed []string) string {
	schema := request.spawn
	if schema == nil {
		return "parent did not advertise agent_spawn"
	}
	if schema.Type != "object" || schema.AdditionalProperties || len(schema.Required) != 1 || schema.Required[0] != "task" {
		return "agent_spawn schema is malformed"
	}
	task, ok := schema.Properties["task"]
	if !ok || task.Type != "string" {
		return "agent_spawn task declaration is malformed"
	}
	if !files {
		if len(schema.Properties) != 1 {
			return "read-only agent_spawn must be task-only"
		}
		return ""
	}
	if len(schema.Properties) != 2 {
		return "file-mode agent_spawn must declare task and optional tools"
	}
	toolsProperty, ok := schema.Properties["tools"]
	if !ok || toolsProperty.Type != "array" || toolsProperty.Items == nil || toolsProperty.Items.Type != "string" || !slices.Equal(toolsProperty.Items.Enum, allowed) {
		return "file-mode agent_spawn tools declaration is malformed"
	}
	return ""
}

func testSubagentFilesOmittedTools(t *testing.T) {
	const file = "note.txt"
	const alpha, beta = "alpha", "beta"
	const prompt = "Ask the file researcher to read note.txt without changing it."
	const waitPrompt = "Wait for the omitted-tools assignment to finish."
	const task = "Read note.txt without changing it."
	dirs := subagentAcceptanceSetup(t)
	writeAppFile(t, filepath.Join(dirs.work, file), alpha)

	spawnSSE := subagentToolCallSSE(t, "spawn-omitted", "agent_spawn", map[string]any{"task": task})
	workerBatch := subagentToolBatchRawSSE(t,
		subagentTestCall{"read-note", "read", `{"path":"note.txt"}`},
		subagentTestCall{"edit-note", "edit", `{"path":"note.txt","edits":[{"oldText":"alpha","newText":"beta"}]}`},
	)
	workerFinal := subagentCompletionSSE("Read note.txt; edit was disabled.")

	var mu sync.Mutex
	parentRequests, workerRequests := 0, 0
	runID := ""
	completed := false
	t.Cleanup(func() {
		if !completed {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if parentRequests != 4 || workerRequests != 2 {
			t.Errorf("model requests: parent=%d worker=%d, want 4 and 2", parentRequests, workerRequests)
		}
	})
	waitSSE := make(chan string, 1)
	q := startParallelFixture(t, dirs, sync.OnceFunc(func() {}), func(w http.ResponseWriter, r *http.Request, request parallelModelRequest) {
		fail := func(reason string) { parallelModelFail(t, w, reason) }
		last := request.last()
		if request.worker {
			mu.Lock()
			workerRequests++
			mu.Unlock()
			if request.task != task {
				fail("worker received the wrong task")
				return
			}
			if got := request.toolNames(); !slices.Equal(got, []string{"read", "agent_report"}) {
				fail("omitted tools did not grant read only")
				return
			}
			switch {
			case last.Role == "user":
				if len(request.users) != 1 {
					fail("worker received more than its assignment")
					return
				}
				_, _ = io.WriteString(w, workerBatch)
			case last.Role == "tool":
				if got := parallelToolResult(request, "read-note"); got != alpha {
					fail("omitted tools did not read the marker")
					return
				}
				if got := parallelToolResult(request, "edit-note"); got != "Tool is not enabled in this session" {
					fail("omitted tools allowed edit")
					return
				}
				_, _ = io.WriteString(w, workerFinal)
			default:
				fail("unexpected worker request")
			}
			return
		}
		mu.Lock()
		parentRequests++
		mu.Unlock()
		if reason := subagentSpawnSchemaError(request, true, []string{"read", "edit", "write"}); reason != "" {
			fail(reason)
			return
		}
		switch {
		case request.task == prompt && last.Role == "user":
			_, _ = io.WriteString(w, spawnSSE)
		case request.task == prompt && last.Role == "tool" && last.ToolCallID == "spawn-omitted":
			var view subagentView
			if json.Unmarshal([]byte(last.Content), &view) != nil || !validSubagentID(view.ID) {
				fail("spawn did not return an ID")
				return
			}
			mu.Lock()
			runID = view.ID
			mu.Unlock()
			_, _ = io.WriteString(w, subagentCompletionSSE("Spawn accepted."))
		case request.task == waitPrompt && last.Role == "user":
			writeSubagentWaitSSE(w, r, waitSSE)
		case request.task == waitPrompt && last.Role == "tool" && last.ToolCallID == "wait-file":
			var result struct {
				ID     string `json:"run_id"`
				Status string `json:"status"`
			}
			mu.Lock()
			wantID := runID
			mu.Unlock()
			if json.Unmarshal([]byte(last.Content), &result) != nil || result.ID != wantID || result.Status != subagentStatusCompleted {
				fail("wait did not report the completed assignment")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Wait complete."))
		default:
			fail("unexpected parent request")
		}
	}, "--tools", "read,edit,write")

	q.write("/agents on files\r")
	q.wait("File researchers enabled")
	q.wait("Limit: 1")
	q.wait("Allowed tools: read, edit,")
	q.wait("write.")

	q.write(prompt + "\r")
	q.wait("Spawn accepted.")
	mu.Lock()
	id := runID
	mu.Unlock()
	if !validSubagentID(id) {
		t.Fatal("spawn result did not provide a run ID")
	}
	waitSSE <- subagentToolCallSSE(t, "wait-file", "agent_wait", map[string]any{"run_ids": []string{id}, "mode": "all"})
	q.write(waitPrompt + "\r")
	q.wait("Wait complete.")

	contents, err := os.ReadFile(filepath.Join(dirs.work, file))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != alpha {
		t.Fatalf("omitted-tools edit changed note.txt to %q, want %q", contents, alpha)
	}
	q.write("/agents " + id + "\r")
	q.waitScreen("Grant: read")
	q.write("/quit\r")
	q.finish()
	completed = true
}

func testSubagentFilesEmptyGrant(t *testing.T) {
	const file = "note.txt"
	const alpha = "alpha"
	const prompt = "Ask the file researcher to work without file tools."
	const waitPrompt = "Wait for the empty-grant assignment to finish."
	const task = "Read note.txt and report without file tools."
	dirs := subagentAcceptanceSetup(t)
	writeAppFile(t, filepath.Join(dirs.work, file), alpha)

	spawnSSE := subagentToolCallSSE(t, "spawn-empty", "agent_spawn", map[string]any{"task": task, "tools": []string{}})
	readCall := subagentToolCallSSE(t, "read-note", "read", map[string]any{"path": "note.txt"})
	reportCall := subagentToolCallSSE(t, "send-report", subagentReportToolName, map[string]any{"text": "empty grant report"})
	workerFinal := subagentCompletionSSE("No file tools; report sent.")

	var mu sync.Mutex
	parentRequests, workerRequests := 0, 0
	runID := ""
	completed := false
	t.Cleanup(func() {
		if !completed {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if parentRequests != 4 || workerRequests != 3 {
			t.Errorf("model requests: parent=%d worker=%d, want 4 and 3", parentRequests, workerRequests)
		}
	})
	waitSSE := make(chan string, 1)
	q := startParallelFixture(t, dirs, sync.OnceFunc(func() {}), func(w http.ResponseWriter, r *http.Request, request parallelModelRequest) {
		fail := func(reason string) { parallelModelFail(t, w, reason) }
		last := request.last()
		if request.worker {
			mu.Lock()
			workerRequests++
			mu.Unlock()
			if request.task != task {
				fail("worker received the wrong task")
				return
			}
			if got := request.toolNames(); !slices.Equal(got, []string{"agent_report"}) {
				fail("empty grant worker advertised extra tools")
				return
			}
			switch {
			case last.Role == "user":
				if len(request.users) != 1 {
					fail("worker received more than its assignment")
					return
				}
				_, _ = io.WriteString(w, readCall)
			case last.Role == "tool" && last.ToolCallID == "read-note":
				if got := parallelToolResult(request, "read-note"); got != "Tool is not enabled in this session" {
					fail("empty grant allowed read")
					return
				}
				_, _ = io.WriteString(w, reportCall)
			case last.Role == "tool" && last.ToolCallID == "send-report":
				if got := parallelToolResult(request, "send-report"); got != "Report delivered to the parent." {
					fail("empty grant report was not delivered")
					return
				}
				_, _ = io.WriteString(w, workerFinal)
			default:
				fail("unexpected worker request")
			}
			return
		}
		mu.Lock()
		parentRequests++
		mu.Unlock()
		if reason := subagentSpawnSchemaError(request, true, []string{"read", "edit", "write"}); reason != "" {
			fail(reason)
			return
		}
		switch {
		case request.task == prompt && last.Role == "user":
			_, _ = io.WriteString(w, spawnSSE)
		case request.task == prompt && last.Role == "tool" && last.ToolCallID == "spawn-empty":
			var view subagentView
			if json.Unmarshal([]byte(last.Content), &view) != nil || !validSubagentID(view.ID) {
				fail("spawn did not return an ID")
				return
			}
			mu.Lock()
			runID = view.ID
			mu.Unlock()
			_, _ = io.WriteString(w, subagentCompletionSSE("Spawn accepted."))
		case request.task == waitPrompt && last.Role == "user":
			writeSubagentWaitSSE(w, r, waitSSE)
		case request.task == waitPrompt && last.Role == "tool" && last.ToolCallID == "wait-file":
			var result struct {
				ID     string `json:"run_id"`
				Status string `json:"status"`
			}
			mu.Lock()
			wantID := runID
			mu.Unlock()
			if json.Unmarshal([]byte(last.Content), &result) != nil || result.ID != wantID || result.Status != subagentStatusCompleted {
				fail("wait did not report the completed assignment")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Wait complete."))
		default:
			fail("unexpected parent request")
		}
	}, "--tools", "read,edit,write")

	q.write("/agents on files\r")
	q.wait("File researchers enabled")
	q.wait("Limit: 1")
	q.write(prompt + "\r")
	q.wait("Spawn accepted.")
	mu.Lock()
	id := runID
	mu.Unlock()
	if !validSubagentID(id) {
		t.Fatal("spawn result did not provide a run ID")
	}
	waitSSE <- subagentToolCallSSE(t, "wait-file", "agent_wait", map[string]any{"run_ids": []string{id}, "mode": "all"})
	q.write(waitPrompt + "\r")
	q.wait("Wait complete.")

	contents, err := os.ReadFile(filepath.Join(dirs.work, file))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != alpha {
		t.Fatalf("empty-grant assignment changed note.txt to %q, want %q", contents, alpha)
	}
	q.write("/agents " + id + "\r")
	q.waitScreen("Grant: none")
	q.write("/quit\r")
	q.finish()
	completed = true
}

func testSubagentFilesParallelDowngrade(t *testing.T) {
	const fileA = "nested/a.txt"
	const markerAFile, markerBFile = "a-marker.txt", "b-marker.txt"
	const aMarker, bMarker = "A_MARKER_3817", "B_MARKER_3817"
	const promptA = "Ask A to write and edit nested/a.txt."
	const promptB = "Ask B to read b-marker.txt."
	const waitPrompt = "Wait for both file assignments to finish."
	const taskA = "Write one to nested/a.txt, edit it to two, and try to read a-marker.txt."
	const taskB = "Read b-marker.txt and try to edit it."
	dirs := subagentAcceptanceSetup(t)
	writeAppFile(t, filepath.Join(dirs.work, markerAFile), aMarker)
	writeAppFile(t, filepath.Join(dirs.work, markerBFile), bMarker)

	releaseCh := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseCh) })
	aEntry, bEntry := make(chan struct{}, 1), make(chan struct{}, 1)
	spawnASSE := subagentToolCallSSE(t, "spawn-a", "agent_spawn", map[string]any{
		"task": taskA, "tools": []string{"write", "edit"},
	})
	spawnBSSE := subagentToolCallSSE(t, "spawn-b", "agent_spawn", map[string]any{
		"task": taskB, "tools": []string{"read"},
	})
	aBatch := subagentToolBatchRawSSE(t,
		subagentTestCall{"a-write", "write", `{"path":"nested/a.txt","content":"one"}`},
		subagentTestCall{"a-edit", "edit", `{"path":"nested/a.txt","edits":[{"oldText":"one","newText":"two"}]}`},
		subagentTestCall{"a-read", "read", `{"path":"a-marker.txt"}`},
	)
	bBatch := subagentToolBatchRawSSE(t,
		subagentTestCall{"b-read", "read", `{"path":"b-marker.txt"}`},
		subagentTestCall{"b-edit", "edit", `{"path":"b-marker.txt","edits":[{"oldText":"B_MARKER_3817","newText":"changed"}]}`},
	)
	aFinal := subagentCompletionSSE("A wrote two.")
	bFinal := subagentCompletionSSE("B read its marker.")

	var mu sync.Mutex
	parentRequests, workerA, workerB := 0, 0, 0
	idA, idB := "", ""
	completed := false
	t.Cleanup(func() {
		if !completed {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if parentRequests != 6 || workerA != 2 || workerB != 2 {
			t.Errorf("model requests: parent=%d workerA=%d workerB=%d, want 6, 2, 2", parentRequests, workerA, workerB)
		}
	})
	waitSSE := make(chan string, 1)
	q := startParallelFixture(t, dirs, release, func(w http.ResponseWriter, r *http.Request, request parallelModelRequest) {
		fail := func(reason string) { parallelModelFail(t, w, reason) }
		last := request.last()
		if request.worker {
			switch request.task {
			case taskA:
				mu.Lock()
				workerA++
				mu.Unlock()
				if got := request.toolNames(); !slices.Equal(got, []string{"write", "edit", "agent_report"}) {
					fail("A advertised the wrong tools")
					return
				}
				switch {
				case last.Role == "user":
					if len(request.users) != 1 {
						fail("A received more than its assignment")
						return
					}
					aEntry <- struct{}{}
					select {
					case <-releaseCh:
					case <-r.Context().Done():
						fail("held A request cancelled before downgrade")
						return
					}
					_, _ = io.WriteString(w, aBatch)
				case last.Role == "tool":
					if got := parallelToolResult(request, "a-write"); !strings.Contains(got, "Successfully wrote to nested/a.txt") || strings.Contains(got, "not enabled") {
						fail("A write did not succeed")
						return
					}
					if got := parallelToolResult(request, "a-edit"); !strings.Contains(got, "Successfully edited nested/a.txt") || strings.Contains(got, "not enabled") {
						fail("A edit did not succeed")
						return
					}
					if got := parallelToolResult(request, "a-read"); got != "Tool is not enabled in this session" {
						fail("A read was not disabled")
						return
					}
					_, _ = io.WriteString(w, aFinal)
				default:
					fail("unexpected A request")
				}
			case taskB:
				mu.Lock()
				workerB++
				mu.Unlock()
				if got := request.toolNames(); !slices.Equal(got, []string{"read", "agent_report"}) {
					fail("B advertised the wrong tools")
					return
				}
				switch {
				case last.Role == "user":
					if len(request.users) != 1 {
						fail("B received more than its assignment")
						return
					}
					bEntry <- struct{}{}
					select {
					case <-releaseCh:
					case <-r.Context().Done():
						fail("held B request cancelled before downgrade")
						return
					}
					_, _ = io.WriteString(w, bBatch)
				case last.Role == "tool":
					if got := parallelToolResult(request, "b-read"); got != bMarker {
						fail("B did not read its marker")
						return
					}
					if got := parallelToolResult(request, "b-edit"); got != "Tool is not enabled in this session" {
						fail("B edit was not disabled")
						return
					}
					_, _ = io.WriteString(w, bFinal)
				default:
					fail("unexpected B request")
				}
			default:
				fail("unexpected worker task")
			}
			return
		}
		mu.Lock()
		parentRequests++
		mu.Unlock()
		if request.task == waitPrompt {
			if reason := subagentSpawnSchemaError(request, false, nil); reason != "" {
				fail(reason)
				return
			}
		} else if reason := subagentSpawnSchemaError(request, true, []string{"read", "edit", "write"}); reason != "" {
			fail(reason)
			return
		}
		switch {
		case request.task == promptA && last.Role == "user":
			_, _ = io.WriteString(w, spawnASSE)
		case request.task == promptA && last.Role == "tool" && last.ToolCallID == "spawn-a":
			var view subagentView
			if json.Unmarshal([]byte(last.Content), &view) != nil || !validSubagentID(view.ID) {
				fail("spawn A did not return an ID")
				return
			}
			mu.Lock()
			idA = view.ID
			mu.Unlock()
			_, _ = io.WriteString(w, subagentCompletionSSE("A accepted."))
		case request.task == promptB && last.Role == "user":
			_, _ = io.WriteString(w, spawnBSSE)
		case request.task == promptB && last.Role == "tool" && last.ToolCallID == "spawn-b":
			var view subagentView
			if json.Unmarshal([]byte(last.Content), &view) != nil || !validSubagentID(view.ID) {
				fail("spawn B did not return an ID")
				return
			}
			mu.Lock()
			idB = view.ID
			mu.Unlock()
			_, _ = io.WriteString(w, subagentCompletionSSE("B accepted."))
		case request.task == waitPrompt && last.Role == "user":
			writeSubagentWaitSSE(w, r, waitSSE)
		case request.task == waitPrompt && last.Role == "tool" && last.ToolCallID == "wait-both":
			var result struct {
				Runs []struct {
					ID     string `json:"run_id"`
					Status string `json:"status"`
				} `json:"runs"`
			}
			mu.Lock()
			wantA, wantB := idA, idB
			mu.Unlock()
			if json.Unmarshal([]byte(last.Content), &result) != nil || len(result.Runs) != 2 ||
				result.Runs[0].ID != wantA || result.Runs[0].Status != subagentStatusCompleted ||
				result.Runs[1].ID != wantB || result.Runs[1].Status != subagentStatusCompleted {
				fail("wait did not report both completed file assignments")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Wait complete."))
		default:
			fail("unexpected parent request")
		}
	}, "--tools", "read,edit,write")

	q.write("/agents on parallel files\r")
	q.wait("Parallel file researchers enabled")
	q.wait("Limit: 8")
	q.write(promptA + "\r")
	q.wait("A accepted.")
	waitSubagentInteractiveEvent(t, aEntry, "A first worker request")
	q.write(promptB + "\r")
	q.wait("B accepted.")
	waitSubagentInteractiveEvent(t, bEntry, "B first worker request")
	mu.Lock()
	a, b := idA, idB
	mu.Unlock()
	if !validSubagentID(a) || !validSubagentID(b) || a == b {
		t.Fatalf("expected two distinct IDs, got %q and %q", a, b)
	}

	q.write("/agents on parallel\r")
	q.wait("Parallel researchers enabled")
	q.wait("Accepted file writers keep their grants")
	q.wait(a + ": write, edit")
	release()
	waitSSE <- subagentToolCallSSE(t, "wait-both", "agent_wait", map[string]any{"run_ids": []string{a, b}, "mode": "all"})
	q.write(waitPrompt + "\r")
	q.wait("Wait complete.")

	contents, err := os.ReadFile(filepath.Join(dirs.work, fileA))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "two" {
		t.Fatalf("nested/a.txt = %q, want two", contents)
	}
	for _, tc := range []struct{ file, want string }{
		{markerAFile, aMarker},
		{markerBFile, bMarker},
	} {
		contents, err := os.ReadFile(filepath.Join(dirs.work, tc.file))
		if err != nil {
			t.Fatal(err)
		}
		if string(contents) != tc.want {
			t.Fatalf("%s = %q, want %q", tc.file, contents, tc.want)
		}
	}
	q.write("/agents " + a + "\r")
	q.waitScreen("Grant: write, edit")
	q.write("/agents " + b + "\r")
	q.waitScreen("Grant: read")
	q.write("/quit\r")
	q.finish()
	completed = true
}

func testSubagentFilesEditErrors(t *testing.T) {
	const dupFile, blocker = "dup.txt", "blocker"
	const dupText, blockerText = "dup dup", "blocker"
	const prompt = "Ask the file researcher to try an ambiguous edit and a blocked write."
	const waitPrompt = "Wait for the edit-error assignment to finish."
	const task = "Try to edit the repeated word and write inside the blocker file."
	dirs := subagentAcceptanceSetup(t)
	writeAppFile(t, filepath.Join(dirs.work, dupFile), dupText)
	writeAppFile(t, filepath.Join(dirs.work, blocker), blockerText)

	spawnSSE := subagentToolCallSSE(t, "spawn-errors", "agent_spawn", map[string]any{
		"task": task, "tools": []string{"edit", "write"},
	})
	batch := subagentToolBatchRawSSE(t,
		subagentTestCall{"edit-dup", "edit", `{"path":"dup.txt","edits":[{"oldText":"dup","newText":"changed"}]}`},
		subagentTestCall{"write-child", "write", `{"path":"blocker/child.txt","content":"child"}`},
	)
	workerFinal := subagentCompletionSSE("Both file operations returned errors.")

	var mu sync.Mutex
	parentRequests, workerRequests := 0, 0
	runID := ""
	completed := false
	t.Cleanup(func() {
		if !completed {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if parentRequests != 4 || workerRequests != 2 {
			t.Errorf("model requests: parent=%d worker=%d, want 4 and 2", parentRequests, workerRequests)
		}
	})
	waitSSE := make(chan string, 1)
	q := startParallelFixture(t, dirs, sync.OnceFunc(func() {}), func(w http.ResponseWriter, r *http.Request, request parallelModelRequest) {
		fail := func(reason string) { parallelModelFail(t, w, reason) }
		last := request.last()
		if request.worker {
			mu.Lock()
			workerRequests++
			mu.Unlock()
			if request.task != task {
				fail("worker received the wrong task")
				return
			}
			if got := request.toolNames(); !slices.Equal(got, []string{"edit", "write", "agent_report"}) {
				fail("worker advertised the wrong tools")
				return
			}
			switch {
			case last.Role == "user":
				if len(request.users) != 1 {
					fail("worker received more than its assignment")
					return
				}
				_, _ = io.WriteString(w, batch)
			case last.Role == "tool":
				if got := parallelToolResult(request, "edit-dup"); !strings.HasPrefix(got, "edit: ") || !strings.Contains(got, "matches multiple locations") || strings.Contains(got, "not enabled") {
					fail("ambiguous edit did not return the edit error")
					return
				}
				if got := parallelToolResult(request, "write-child"); !strings.HasPrefix(got, "write: ") || strings.Contains(got, "not enabled") || strings.Contains(got, "Successfully wrote") {
					fail("blocked write did not return the write error")
					return
				}
				_, _ = io.WriteString(w, workerFinal)
			default:
				fail("unexpected worker request")
			}
			return
		}
		mu.Lock()
		parentRequests++
		mu.Unlock()
		if reason := subagentSpawnSchemaError(request, true, []string{"read", "edit", "write"}); reason != "" {
			fail(reason)
			return
		}
		switch {
		case request.task == prompt && last.Role == "user":
			_, _ = io.WriteString(w, spawnSSE)
		case request.task == prompt && last.Role == "tool" && last.ToolCallID == "spawn-errors":
			var view subagentView
			if json.Unmarshal([]byte(last.Content), &view) != nil || !validSubagentID(view.ID) {
				fail("spawn did not return an ID")
				return
			}
			mu.Lock()
			runID = view.ID
			mu.Unlock()
			_, _ = io.WriteString(w, subagentCompletionSSE("Spawn accepted."))
		case request.task == waitPrompt && last.Role == "user":
			writeSubagentWaitSSE(w, r, waitSSE)
		case request.task == waitPrompt && last.Role == "tool" && last.ToolCallID == "wait-file":
			var result struct {
				ID     string `json:"run_id"`
				Status string `json:"status"`
			}
			mu.Lock()
			wantID := runID
			mu.Unlock()
			if json.Unmarshal([]byte(last.Content), &result) != nil || result.ID != wantID || result.Status != subagentStatusCompleted {
				fail("wait did not report the completed assignment")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Wait complete."))
		default:
			fail("unexpected parent request")
		}
	}, "--tools", "read,edit,write")

	q.write("/agents on files\r")
	q.wait("File researchers enabled")
	q.wait("Limit: 1")
	q.write(prompt + "\r")
	q.wait("Spawn accepted.")
	mu.Lock()
	id := runID
	mu.Unlock()
	if !validSubagentID(id) {
		t.Fatal("spawn result did not provide a run ID")
	}
	waitSSE <- subagentToolCallSSE(t, "wait-file", "agent_wait", map[string]any{"run_ids": []string{id}, "mode": "all"})
	q.write(waitPrompt + "\r")
	q.wait("Wait complete.")

	for _, tc := range []struct{ file, want string }{
		{dupFile, dupText},
		{blocker, blockerText},
	} {
		contents, err := os.ReadFile(filepath.Join(dirs.work, tc.file))
		if err != nil {
			t.Fatal(err)
		}
		if string(contents) != tc.want {
			t.Fatalf("%s = %q, want %q", tc.file, contents, tc.want)
		}
	}
	if _, err := os.Stat(filepath.Join(dirs.work, blocker, "child.txt")); err == nil {
		t.Fatal("blocked write created a child file")
	}
	q.write("/quit\r")
	q.finish()
	completed = true
}

func testSubagentFilesPrematureStream(t *testing.T) {
	const file = "note.txt"
	const alpha = "alpha"
	const prompt = "Ask the file researcher to edit note.txt from alpha to beta."
	const waitPrompt = "Wait for the premature-stream assignment."
	const task = "Edit note.txt from alpha to beta."
	dirs := subagentAcceptanceSetup(t)
	writeAppFile(t, filepath.Join(dirs.work, file), alpha)

	spawnSSE := subagentToolCallSSE(t, "spawn-premature", "agent_spawn", map[string]any{
		"task": task, "tools": []string{"edit"},
	})
	valid := subagentToolCallRawSSE(t, "edit-premature", "edit", `{"path":"note.txt","edits":[{"oldText":"alpha","newText":"beta"}]}`)
	cut := strings.Index(valid, "\n\n")
	if cut < 0 {
		t.Fatal("valid edit stream has no event boundary")
	}
	prematureStream := valid[:cut+2]
	if strings.Contains(prematureStream, `"finish_reason":"tool_calls"`) {
		t.Fatal("premature stream already contains the finish reason")
	}

	var mu sync.Mutex
	parentRequests, workerRequests := 0, 0
	runID := ""
	completed := false
	t.Cleanup(func() {
		if !completed {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if parentRequests != 4 || workerRequests != 1 {
			t.Errorf("model requests: parent=%d worker=%d, want 4 and 1", parentRequests, workerRequests)
		}
	})
	waitSSE := make(chan string, 1)
	q := startParallelFixture(t, dirs, sync.OnceFunc(func() {}), func(w http.ResponseWriter, r *http.Request, request parallelModelRequest) {
		fail := func(reason string) { parallelModelFail(t, w, reason) }
		last := request.last()
		if request.worker {
			mu.Lock()
			workerRequests++
			mu.Unlock()
			if request.task != task {
				fail("worker received the wrong task")
				return
			}
			if got := request.toolNames(); !slices.Equal(got, []string{"edit", "agent_report"}) {
				fail("worker advertised the wrong tools")
				return
			}
			if last.Role != "user" || len(request.users) != 1 {
				fail("unexpected worker request before the premature stream")
				return
			}
			_, _ = io.WriteString(w, prematureStream)
			return
		}
		mu.Lock()
		parentRequests++
		mu.Unlock()
		if reason := subagentSpawnSchemaError(request, true, []string{"read", "edit", "write"}); reason != "" {
			fail(reason)
			return
		}
		switch {
		case request.task == prompt && last.Role == "user":
			_, _ = io.WriteString(w, spawnSSE)
		case request.task == prompt && last.Role == "tool" && last.ToolCallID == "spawn-premature":
			var view subagentView
			if json.Unmarshal([]byte(last.Content), &view) != nil || !validSubagentID(view.ID) {
				fail("spawn did not return an ID")
				return
			}
			mu.Lock()
			runID = view.ID
			mu.Unlock()
			_, _ = io.WriteString(w, subagentCompletionSSE("Spawn accepted."))
		case request.task == waitPrompt && last.Role == "user":
			writeSubagentWaitSSE(w, r, waitSSE)
		case request.task == waitPrompt && last.Role == "tool" && last.ToolCallID == "wait-file":
			var result struct {
				ID     string `json:"run_id"`
				Status string `json:"status"`
				Answer string `json:"untrusted_answer"`
			}
			mu.Lock()
			wantID := runID
			mu.Unlock()
			if json.Unmarshal([]byte(last.Content), &result) != nil || result.ID != wantID || result.Status != subagentStatusFailed || result.Answer != "" {
				fail("wait did not report the failed premature stream")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Wait complete."))
		default:
			fail("unexpected parent request")
		}
	}, "--tools", "read,edit,write")

	q.write("/agents on files\r")
	q.wait("File researchers enabled")
	q.wait("Limit: 1")
	q.write(prompt + "\r")
	q.wait("Spawn accepted.")
	mu.Lock()
	id := runID
	mu.Unlock()
	if !validSubagentID(id) {
		t.Fatal("spawn result did not provide a run ID")
	}
	waitSSE <- subagentToolCallSSE(t, "wait-file", "agent_wait", map[string]any{"run_ids": []string{id}, "mode": "all"})
	q.write(waitPrompt + "\r")
	q.wait("Wait complete.")

	contents, err := os.ReadFile(filepath.Join(dirs.work, file))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != alpha {
		t.Fatalf("premature edit stream changed note.txt to %q, want %q", contents, alpha)
	}
	q.write("/quit\r")
	q.finish()
	completed = true
}

func testSubagentFilesNoReplayAfter503(t *testing.T) {
	const file = "note.txt"
	const original, edited = "end", "x-end"
	const promptOne = "Ask the editor to change end to x-end."
	const waitOne = "Wait for the editor whose result is lost."
	const promptTwo = "Ask a reader to do nothing after the lost result."
	const waitTwo = "Wait for the reader after the lost result."
	const taskOne = "Edit note.txt by replacing end with x-end."
	const taskTwo = "Read no files and finish without changes."
	dirs := subagentAcceptanceSetup(t)
	writeAppFile(t, filepath.Join(dirs.work, file), original)

	spawnOneSSE := subagentToolCallSSE(t, "spawn-one", "agent_spawn", map[string]any{
		"task": taskOne, "tools": []string{"edit"},
	})
	editSSE := subagentToolCallSSE(t, "edit-once", "edit", map[string]any{
		"path": file, "edits": []map[string]string{{"oldText": original, "newText": edited}},
	})
	spawnTwoSSE := subagentToolCallSSE(t, "spawn-two", "agent_spawn", map[string]any{"task": taskTwo})
	workerTwoFinal := subagentCompletionSSE("No changes needed.")

	var mu sync.Mutex
	parentRequests, workerOne, workerTwo := 0, 0, 0
	idOne, idTwo := "", ""
	completed := false
	t.Cleanup(func() {
		if !completed {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if parentRequests != 8 || workerOne != 2 || workerTwo != 1 {
			t.Errorf("model requests: parent=%d workerOne=%d workerTwo=%d, want 8, 2, 1", parentRequests, workerOne, workerTwo)
		}
	})
	waitSSE := make(chan string, 2)
	q := startParallelFixture(t, dirs, sync.OnceFunc(func() {}), func(w http.ResponseWriter, r *http.Request, request parallelModelRequest) {
		fail := func(reason string) { parallelModelFail(t, w, reason) }
		last := request.last()
		if request.worker {
			switch request.task {
			case taskOne:
				mu.Lock()
				workerOne++
				n := workerOne
				mu.Unlock()
				if got := request.toolNames(); !slices.Equal(got, []string{"edit", "agent_report"}) {
					fail("first worker advertised the wrong tools")
					return
				}
				if n == 1 {
					if last.Role != "user" || len(request.users) != 1 {
						fail("first worker request lacked its assignment")
						return
					}
					_, _ = io.WriteString(w, editSSE)
					return
				}
				if n == 2 && last.Role == "tool" && last.ToolCallID == "edit-once" {
					if got := parallelToolResult(request, "edit-once"); !strings.Contains(got, "Successfully edited note.txt") || strings.Contains(got, "not enabled") {
						fail("first edit did not succeed before the 503")
						return
					}
					w.Header().Set("Content-Type", "text/plain; charset=utf-8")
					http.Error(w, "service unavailable", http.StatusServiceUnavailable)
					return
				}
				fail("unexpected first worker request")
			case taskTwo:
				mu.Lock()
				workerTwo++
				n := workerTwo
				mu.Unlock()
				if got := request.toolNames(); !slices.Equal(got, []string{"read", "agent_report"}) {
					fail("second worker advertised the wrong tools")
					return
				}
				if last.Role != "user" || len(request.users) != 1 || n != 1 {
					fail("unexpected second worker request")
					return
				}
				_, _ = io.WriteString(w, workerTwoFinal)
			default:
				fail("unexpected worker task")
			}
			return
		}
		mu.Lock()
		parentRequests++
		mu.Unlock()
		if reason := subagentSpawnSchemaError(request, true, []string{"read", "edit", "write"}); reason != "" {
			fail(reason)
			return
		}
		switch {
		case request.task == promptOne && last.Role == "user":
			_, _ = io.WriteString(w, spawnOneSSE)
		case request.task == promptOne && last.Role == "tool" && last.ToolCallID == "spawn-one":
			var view subagentView
			if json.Unmarshal([]byte(last.Content), &view) != nil || !validSubagentID(view.ID) {
				fail("first spawn did not return an ID")
				return
			}
			mu.Lock()
			idOne = view.ID
			mu.Unlock()
			_, _ = io.WriteString(w, subagentCompletionSSE("First accepted."))
		case request.task == waitOne && last.Role == "user":
			writeSubagentWaitSSE(w, r, waitSSE)
		case request.task == waitOne && last.Role == "tool" && last.ToolCallID == "wait-one":
			var result struct {
				ID     string `json:"run_id"`
				Status string `json:"status"`
			}
			mu.Lock()
			wantID := idOne
			mu.Unlock()
			if json.Unmarshal([]byte(last.Content), &result) != nil || result.ID != wantID || result.Status != subagentStatusFailed {
				fail("first wait did not report the lost result")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("First wait complete."))
		case request.task == promptTwo && last.Role == "user":
			_, _ = io.WriteString(w, spawnTwoSSE)
		case request.task == promptTwo && last.Role == "tool" && last.ToolCallID == "spawn-two":
			var view subagentView
			if json.Unmarshal([]byte(last.Content), &view) != nil || !validSubagentID(view.ID) {
				fail("second spawn did not return an ID")
				return
			}
			mu.Lock()
			idTwo = view.ID
			mu.Unlock()
			_, _ = io.WriteString(w, subagentCompletionSSE("Second accepted."))
		case request.task == waitTwo && last.Role == "user":
			writeSubagentWaitSSE(w, r, waitSSE)
		case request.task == waitTwo && last.Role == "tool" && last.ToolCallID == "wait-two":
			var result struct {
				ID     string `json:"run_id"`
				Status string `json:"status"`
			}
			mu.Lock()
			wantTwo := idTwo
			mu.Unlock()
			if json.Unmarshal([]byte(last.Content), &result) != nil || result.ID != wantTwo || result.Status != subagentStatusCompleted {
				fail("second wait did not report its completed run")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Second wait complete."))
		default:
			fail("unexpected parent request")
		}
	}, "--tools", "read,edit,write")

	q.write("/agents on files\r")
	q.wait("File researchers enabled")
	q.wait("Limit: 1")
	q.write(promptOne + "\r")
	q.wait("First accepted.")
	mu.Lock()
	one := idOne
	mu.Unlock()
	if !validSubagentID(one) {
		t.Fatal("first spawn result did not provide a run ID")
	}
	waitSSE <- subagentToolCallSSE(t, "wait-one", "agent_wait", map[string]any{"run_ids": []string{one}, "mode": "all"})
	q.write(waitOne + "\r")
	q.wait("First wait complete.")

	contents, err := os.ReadFile(filepath.Join(dirs.work, file))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != edited {
		t.Fatalf("lost edit changed note.txt to %q, want %q", contents, edited)
	}

	q.write(promptTwo + "\r")
	q.wait("Second accepted.")
	mu.Lock()
	two := idTwo
	mu.Unlock()
	if !validSubagentID(two) || two == one {
		t.Fatalf("expected a distinct second run ID, got %q after %q", two, one)
	}
	waitSSE <- subagentToolCallSSE(t, "wait-two", "agent_wait", map[string]any{"run_ids": []string{two}, "mode": "all"})
	q.write(waitTwo + "\r")
	q.wait("Second wait complete.")

	contents, err = os.ReadFile(filepath.Join(dirs.work, file))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != edited {
		t.Fatalf("lost result replayed and changed note.txt to %q, want %q", contents, edited)
	}
	q.write("/quit\r")
	q.finish()
	completed = true
}

func testSubagentFilesStopAfterEdit(t *testing.T) {
	const file = "note.txt"
	const original, edited = "end", "x-end"
	const prompt = "Ask the editor to change end to x-end and then wait."
	const waitPrompt = "Wait for the stopped editor."
	const task = "Edit note.txt by replacing end with x-end, then wait for the next step."
	dirs := subagentAcceptanceSetup(t)
	writeAppFile(t, filepath.Join(dirs.work, file), original)

	releaseCh := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseCh) })
	entry, cancelled := make(chan struct{}, 1), make(chan struct{}, 1)
	spawnSSE := subagentToolCallSSE(t, "spawn-stop", "agent_spawn", map[string]any{
		"task": task, "tools": []string{"edit"},
	})
	editSSE := subagentToolCallSSE(t, "edit-hold", "edit", map[string]any{
		"path": file, "edits": []map[string]string{{"oldText": original, "newText": edited}},
	})

	var mu sync.Mutex
	parentRequests, workerRequests := 0, 0
	runID := ""
	completed := false
	t.Cleanup(func() {
		if !completed {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if parentRequests != 4 || workerRequests != 2 {
			t.Errorf("model requests: parent=%d worker=%d, want 4 and 2", parentRequests, workerRequests)
		}
	})
	waitSSE := make(chan string, 1)
	q := startParallelFixture(t, dirs, release, func(w http.ResponseWriter, r *http.Request, request parallelModelRequest) {
		fail := func(reason string) { parallelModelFail(t, w, reason) }
		last := request.last()
		if request.worker {
			mu.Lock()
			workerRequests++
			n := workerRequests
			mu.Unlock()
			if request.task != task {
				fail("worker received the wrong task")
				return
			}
			if got := request.toolNames(); !slices.Equal(got, []string{"edit", "agent_report"}) {
				fail("worker advertised the wrong tools")
				return
			}
			if n == 1 {
				if last.Role != "user" || len(request.users) != 1 {
					fail("worker request lacked its assignment")
					return
				}
				_, _ = io.WriteString(w, editSSE)
				return
			}
			if n == 2 && last.Role == "tool" && last.ToolCallID == "edit-hold" {
				if got := parallelToolResult(request, "edit-hold"); !strings.Contains(got, "Successfully edited note.txt") || strings.Contains(got, "not enabled") {
					fail("edit did not succeed before the stop")
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, ": held post-edit request\n\n")
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
				entry <- struct{}{}
				select {
				case <-r.Context().Done():
					cancelled <- struct{}{}
				case <-releaseCh:
					fail("held post-edit request released without a stop")
				}
				return
			}
			fail("unexpected worker request")
			return
		}
		mu.Lock()
		parentRequests++
		mu.Unlock()
		if reason := subagentSpawnSchemaError(request, true, []string{"read", "edit", "write"}); reason != "" {
			fail(reason)
			return
		}
		switch {
		case request.task == prompt && last.Role == "user":
			_, _ = io.WriteString(w, spawnSSE)
		case request.task == prompt && last.Role == "tool" && last.ToolCallID == "spawn-stop":
			var view subagentView
			if json.Unmarshal([]byte(last.Content), &view) != nil || !validSubagentID(view.ID) {
				fail("spawn did not return an ID")
				return
			}
			mu.Lock()
			runID = view.ID
			mu.Unlock()
			_, _ = io.WriteString(w, subagentCompletionSSE("Spawn accepted."))
		case request.task == waitPrompt && last.Role == "user":
			writeSubagentWaitSSE(w, r, waitSSE)
		case request.task == waitPrompt && last.Role == "tool" && last.ToolCallID == "wait-file":
			var result struct {
				ID     string `json:"run_id"`
				Status string `json:"status"`
				Answer string `json:"untrusted_answer"`
			}
			mu.Lock()
			wantID := runID
			mu.Unlock()
			if json.Unmarshal([]byte(last.Content), &result) != nil || result.ID != wantID || result.Status != subagentStatusCancelled || result.Answer != "" {
				fail("wait did not report the cancelled editor")
				return
			}
			_, _ = io.WriteString(w, subagentCompletionSSE("Wait complete."))
		default:
			fail("unexpected parent request")
		}
	}, "--tools", "read,edit,write")

	q.write("/agents on files\r")
	q.wait("File researchers enabled")
	q.wait("Limit: 1")
	q.write(prompt + "\r")
	q.wait("Spawn accepted.")
	mu.Lock()
	id := runID
	mu.Unlock()
	if !validSubagentID(id) {
		t.Fatal("spawn result did not provide a run ID")
	}
	waitSubagentInteractiveEvent(t, entry, "held post-edit worker request")

	stop := "/agents " + id + " stop\r"
	q.write(stop)
	q.waitScreen("Stop researcher?")
	q.write(stop)
	waitSubagentInteractiveEvent(t, cancelled, "post-edit HTTP cancellation")
	q.waitScreen("Researcher cancelled (" + id + ")")

	waitSSE <- subagentToolCallSSE(t, "wait-file", "agent_wait", map[string]any{"run_ids": []string{id}, "mode": "all"})
	q.write(waitPrompt + "\r")
	q.wait("Wait complete.")

	contents, err := os.ReadFile(filepath.Join(dirs.work, file))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != edited {
		t.Fatalf("stopped edit changed note.txt to %q, want %q", contents, edited)
	}
	q.write("/quit\r")
	q.finish()
	completed = true
}
