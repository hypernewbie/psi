//go:build acceptance

package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func subagentCompletionSSE(content string) string {
	chunk, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": content}, "finish_reason": "stop"}},
	})
	return "data: " + string(chunk) + "\n\ndata: [DONE]\n\n"
}

func subagentToolCallSSE(t *testing.T, id, name string, args map[string]any) string {
	t.Helper()
	arguments, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return subagentToolCallRawSSE(t, id, name, string(arguments))
}

func subagentToolCallRawSSE(t *testing.T, id, name, arguments string) string {
	t.Helper()
	start, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{
			"index": 0, "id": id, "type": "function", "function": map[string]any{"name": name, "arguments": arguments},
		}}}, "finish_reason": nil}},
	})
	if err != nil {
		t.Fatal(err)
	}
	finish, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return "data: " + string(start) + "\n\ndata: " + string(finish) + "\n\ndata: [DONE]\n\n"
}

type subagentAcceptanceProcess struct {
	*subagentProc
	t       *testing.T
	ctx     context.Context
	settled bool
}

func subagentAcceptanceLaunch(t *testing.T, binary string, dirs subagentAcceptanceDirs, start subagentStart) (*subagentAcceptanceProcess, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	proc, err := launchSubagentWorker(ctx, subagentLaunchSpec{Executable: binary, Dir: dirs.work, Start: start})
	if err != nil {
		cancel()
		t.Fatalf("launch worker process: %v", err)
	}
	child := &subagentAcceptanceProcess{subagentProc: proc, t: t, ctx: ctx}
	t.Cleanup(func() {
		if !child.settled {
			proc.terminate()
			proc.wait()
		}
		cancel()
	})
	return child, ctx
}

func (p *subagentAcceptanceProcess) wait() subagentExit {
	p.t.Helper()
	result := make(chan subagentExit, 1)
	go func() { result <- p.subagentProc.wait() }()
	select {
	case exit := <-result:
		p.settled = true
		return exit
	case <-p.ctx.Done():
		p.t.Fatal("worker did not exit")
		return subagentExit{}
	}
}

func subagentAcceptanceFrames(t *testing.T, proc *subagentAcceptanceProcess, ctx context.Context) []subagentFrame {
	t.Helper()
	var frames []subagentFrame
	for {
		frame, err := proc.next(ctx)
		if err != nil {
			t.Fatalf("read worker frame: %v; frames=%+v", err, frames)
		}
		frames = append(frames, frame)
		if frame.Type == subagentFrameFinal {
			if _, err := proc.next(ctx); !errors.Is(err, io.EOF) {
				t.Fatalf("worker stream after final = %v, want EOF", err)
			}
			return frames
		}
	}
}

// Interrupting a drain is not evidence that the peer closed stdout cleanly,
// even if a valid final frame was received before the interruption.
func TestSubagentForcedDrainIsNotEOF(t *testing.T) {
	stdio, link := subagentAcceptanceStdio(t, "worker-drain")

	_, stdout := stdio.childSpec()
	for _, frame := range []any{
		subagentReadyFrame{Type: subagentFrameReady, Version: subagentProtocolVersion},
		subagentAcceptedFrame{Type: subagentFrameAccepted, ID: "worker-drain"},
		subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-drain", Status: subagentStatusCompleted, Text: "done"},
	} {
		if _, err := stdout.Write(mustEncode(t, frame)); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	proc := &subagentProc{link: link}
	for _, want := range []string{subagentFrameReady, subagentFrameAccepted, subagentFrameFinal} {
		frame, err := proc.next(ctx)
		if err != nil || frame.Type != want {
			t.Fatalf("waiting for %s: frame = %+v, err = %v", want, frame, err)
		}
	}

	// Keep the peer's write end open to distinguish forced drain from EOF.
	stdio.interruptOutput()
	select {
	case <-stdio.stdoutPumpDone():
	case <-ctx.Done():
		t.Fatal("stdout pump did not stop after interruption")
	}
	_, err := proc.next(ctx)
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, ctx.Err()) {
		t.Fatalf("interrupted worker stream = %v, want a transport error", err)
	}
}

func subagentAcceptanceProvider(t *testing.T, serve http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/v1/chat/completions" {
			t.Error("unexpected worker provider request method or route")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		serve(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

type subagentAcceptanceMessage struct {
	Role       string
	Content    string
	ToolCallID string `json:"tool_call_id"`
}

func subagentAcceptanceRequest(t *testing.T, body string) []subagentAcceptanceMessage {
	t.Helper()
	if strings.Contains(body, "synthetic-host-secret") {
		t.Fatal("worker request included a host secret")
	}
	var request struct {
		Messages []subagentAcceptanceMessage
		Tools    []struct{ Function struct{ Name string } }
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal("worker request was not a completions request")
	}
	if len(request.Tools) != 1 || request.Tools[0].Function.Name != subagentReportToolName {
		t.Fatal("worker must advertise only agent_report")
	}
	return request.Messages
}

func TestSubagentRoundTrip(t *testing.T) {
	binary := subagentAcceptanceBinary(t)

	t.Run("report and final", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		reportSSE := subagentToolCallSSE(t, "call_report", subagentReportToolName, map[string]any{"text": "acceptance finding"})
		finalSSE := subagentCompletionSSE("acceptance final answer")
		var requests atomic.Int32
		var authSeen atomic.Bool
		var mu sync.Mutex
		var bodies []string
		server := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
			n := requests.Add(1)
			if _, present := r.Header["Authorization"]; present {
				authSeen.Store(true)
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error("could not read worker request body")
				http.Error(w, "unreadable request", http.StatusBadRequest)
				return
			}
			mu.Lock()
			bodies = append(bodies, string(data))
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			if n == 1 {
				_, _ = io.WriteString(w, reportSSE)
				return
			}
			if n == 2 {
				_, _ = io.WriteString(w, finalSSE)
				return
			}
			http.Error(w, "unexpected request", http.StatusBadRequest)
		})
		start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-acceptance")
		proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
		frames := subagentAcceptanceFrames(t, proc, ctx)
		exit := proc.wait()
		if !exit.Exited || exit.Code != 0 || exit.Err != nil || exit.ProcessCloseErr != nil || exit.RetireErr != nil {
			t.Fatalf("worker exit = %+v", exit)
		}
		if authSeen.Load() || requests.Load() != 2 {
			t.Fatalf("requests=%d authSeen=%v", requests.Load(), authSeen.Load())
		}
		if len(frames) != 3 || frames[0].Type != subagentFrameAccepted || frames[0].ID != start.ID ||
			frames[1].Type != subagentFrameReport || frames[1].ID != start.ID || frames[1].Text != "acceptance finding" ||
			frames[2].Type != subagentFrameFinal || frames[2].ID != start.ID || frames[2].Status != subagentStatusCompleted || frames[2].Text != "acceptance final answer" {
			t.Fatalf("process frames = %+v", frames)
		}
		mu.Lock()
		first, second := bodies[0], bodies[1]
		mu.Unlock()
		initial := subagentAcceptanceRequest(t, first)
		if len(initial) != 2 || initial[0].Role != "system" || initial[1].Role != "user" || initial[1].Content != start.Task {
			t.Fatal("worker must send a fresh system prompt and the separate host task")
		}
		for _, marker := range []string{start.Role.Instructions, start.Context[0].Content, "Do not launch another Psi subagent by any means", filepath.ToSlash(dirs.work)} {
			if !strings.Contains(initial[0].Content, marker) {
				t.Errorf("worker system prompt missing expected marker %q", marker)
			}
		}
		continued := subagentAcceptanceRequest(t, second)
		wantResult := subagentAcceptanceMessage{Role: "tool", ToolCallID: "call_report", Content: "Report delivered to the parent."}
		if len(continued) != 4 || continued[3] != wantResult {
			t.Fatal("second request missing the attributed report result")
		}
		subagentAcceptanceAssertEmpty(t, dirs)
	})
}
