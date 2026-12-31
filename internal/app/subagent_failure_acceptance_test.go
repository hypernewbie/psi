//go:build acceptance

package app

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func subagentFinishReasonSSE(reason string) string {
	chunk, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": reason}},
	})
	return "data: " + string(chunk) + "\n\ndata: [DONE]\n\n"
}

func subagentAcceptanceHoldRequest(t *testing.T) (*httptest.Server, <-chan struct{}, *atomic.Int32) {
	t.Helper()
	started, release := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	server := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) != 1 {
			http.Error(w, "unexpected second request", http.StatusBadRequest)
			return
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error("could not read held worker request")
			return
		}
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	t.Cleanup(func() { close(release) })
	return server, started, &requests
}

func TestSubagentFailures(t *testing.T) {
	binary := subagentAcceptanceBinary(t)

	t.Run("forbidden call has no effect", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		marker := filepath.Join(t.TempDir(), "acceptance-forbidden-marker")
		writeSSE := subagentToolCallSSE(t, "call_write", "write", map[string]any{"path": marker, "content": "forbidden"})
		finalSSE := subagentCompletionSSE("answer after forbidden call")
		var requests atomic.Int32
		var mu sync.Mutex
		var bodies []string
		server := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
			n := requests.Add(1)
			data, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(data))
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			if n == 1 {
				_, _ = io.WriteString(w, writeSSE)
				return
			}
			if n == 2 {
				_, _ = io.WriteString(w, finalSSE)
				return
			}
			http.Error(w, "unexpected request", http.StatusBadRequest)
		})
		start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-forbidden")
		proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
		frames := subagentAcceptanceFrames(t, proc, ctx)
		exit := proc.wait()
		if !exit.Exited || exit.Code != 0 || exit.ProcessCloseErr != nil || exit.RetireErr != nil {
			t.Fatalf("forbidden-call worker exit = %+v", exit)
		}
		if requests.Load() != 2 {
			t.Fatalf("forbidden call requests = %d", requests.Load())
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("forbidden write tool created %s: %v", marker, err)
		}
		if len(frames) != 2 || frames[1].Status != subagentStatusCompleted || frames[1].Text != "answer after forbidden call" {
			t.Fatalf("forbidden call frames = %+v", frames)
		}
		mu.Lock()
		second := bodies[1]
		mu.Unlock()
		continued := subagentAcceptanceRequest(t, second)
		wantResult := subagentAcceptanceMessage{Role: "tool", ToolCallID: "call_write", Content: "Tool is not enabled in this session"}
		if len(continued) != 4 || continued[3] != wantResult {
			t.Fatal("second request missing the attributed disabled-tool result")
		}
		subagentAcceptanceAssertEmpty(t, dirs)
	})

	t.Run("partial tool stream", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		partial, err := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{
				"index": 0, "id": "call_partial", "type": "function",
				// Valid arguments alone must not trigger dispatch before the stream finishes.
				"function": map[string]any{"name": subagentReportToolName, "arguments": `{"text":"partial"}`},
			}}}, "finish_reason": nil}},
		})
		if err != nil {
			t.Fatal(err)
		}
		partialSSE := "data: " + string(partial) + "\n\n"
		var requests atomic.Int32
		server := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, partialSSE)
		})
		start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-partial")
		proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
		frames := subagentAcceptanceFrames(t, proc, ctx)
		exit := proc.wait()
		if !exit.Exited || exit.Code == 0 {
			t.Fatalf("partial stream worker exit = %+v", exit)
		}
		if requests.Load() != 1 {
			t.Fatalf("partial stream requests = %d", requests.Load())
		}
		if len(frames) != 2 || frames[1].Status != subagentStatusFailed || !strings.Contains(frames[1].Error, "stream ended without finish_reason") {
			t.Fatalf("partial stream frames = %+v", frames)
		}
		subagentAcceptanceAssertEmpty(t, dirs)
	})

	t.Run("redirect", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		var targetRequests atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetRequests.Add(1)
			http.Error(w, "unexpected redirect follow", http.StatusBadRequest)
		}))
		t.Cleanup(target.Close)
		var redirectRequests atomic.Int32
		redirect := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
			redirectRequests.Add(1)
			http.Redirect(w, r, target.URL+"/v1/chat/completions", http.StatusTemporaryRedirect)
		})
		start := subagentAcceptanceStart(t, dirs, redirect.URL+"/v1", "worker-redirect")
		proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
		frames := subagentAcceptanceFrames(t, proc, ctx)
		exit := proc.wait()
		if !exit.Exited || exit.Code == 0 {
			t.Fatalf("redirect worker exit = %+v", exit)
		}
		if redirectRequests.Load() != 1 || targetRequests.Load() != 0 {
			t.Fatalf("redirect requests=%d target requests=%d", redirectRequests.Load(), targetRequests.Load())
		}
		if len(frames) != 2 || frames[1].Status != subagentStatusFailed || !strings.Contains(frames[1].Error, "status 307") {
			t.Fatalf("redirect frames = %+v", frames)
		}
		subagentAcceptanceAssertEmpty(t, dirs)
	})

	t.Run("provider failures", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			status  int
			headers map[string]string
		}{
			{"refusal", http.StatusBadRequest, nil},
			{"429 retry-after", http.StatusTooManyRequests, map[string]string{"Retry-After": "1"}},
			{"503", http.StatusServiceUnavailable, nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dirs := subagentAcceptanceSetup(t)
				var requests atomic.Int32
				server := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					for name, value := range tc.headers {
						w.Header().Set(name, value)
					}
					http.Error(w, "synthetic provider failure", tc.status)
				})
				start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-provider-failure")
				proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
				frames := subagentAcceptanceFrames(t, proc, ctx)
				exit := proc.wait()
				if !exit.Exited || exit.Code == 0 || exit.ProcessCloseErr != nil || exit.RetireErr != nil {
					t.Fatalf("provider failure worker exit = %+v", exit)
				}
				if requests.Load() != 1 {
					t.Fatalf("provider failure requests = %d", requests.Load())
				}
				if len(frames) != 2 || frames[1].Status != subagentStatusFailed || !strings.Contains(frames[1].Error, "status "+strconv.Itoa(tc.status)) {
					t.Fatalf("provider failure frames = %+v", frames)
				}
				subagentAcceptanceAssertEmpty(t, dirs)
			})
		}
		t.Run("content filter refusal", func(t *testing.T) {
			dirs := subagentAcceptanceSetup(t)
			var requests atomic.Int32
			sse := subagentFinishReasonSSE("content_filter")
			server := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, sse)
			})
			start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-content-filter")
			proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
			frames := subagentAcceptanceFrames(t, proc, ctx)
			exit := proc.wait()
			if !exit.Exited || exit.Code == 0 || exit.ProcessCloseErr != nil || exit.RetireErr != nil {
				t.Fatalf("refusal worker exit = %+v", exit)
			}
			if requests.Load() != 1 {
				t.Fatalf("refusal requests = %d", requests.Load())
			}
			if len(frames) != 2 || frames[1].Status != subagentStatusFailed || !strings.Contains(frames[1].Error, "provider returned an error finish reason") {
				t.Fatalf("refusal frames = %+v", frames)
			}
			subagentAcceptanceAssertEmpty(t, dirs)
		})
	})

	t.Run("host closes input", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		server, started, requests := subagentAcceptanceHoldRequest(t)
		start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-eof")
		proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
		frame, err := proc.next(ctx)
		if err != nil || frame.Type != subagentFrameAccepted {
			t.Fatalf("accepted frame = %+v, %v", frame, err)
		}
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("worker did not start its provider request")
		}
		proc.link.closeInput()
		frames := subagentAcceptanceFrames(t, proc, ctx)
		exit := proc.wait()
		if !exit.Exited || exit.Code == 0 || exit.ProcessCloseErr != nil || exit.RetireErr != nil {
			t.Fatalf("EOF worker exit = %+v", exit)
		}
		if requests.Load() != 1 {
			t.Fatalf("EOF worker requests = %d", requests.Load())
		}
		if len(frames) != 1 || frames[0].Type != subagentFrameFinal || frames[0].Status != subagentStatusCancelled || frames[0].Error != "parent closed input" {
			t.Fatalf("EOF worker frames = %+v", frames)
		}
		subagentAcceptanceAssertEmpty(t, dirs)
	})

	t.Run("termination", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		server, started, requests := subagentAcceptanceHoldRequest(t)
		start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-terminate")
		proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
		frame, err := proc.next(ctx)
		if err != nil || frame.Type != subagentFrameAccepted {
			t.Fatalf("accepted frame = %+v, %v", frame, err)
		}
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("worker did not start its provider request")
		}
		proc.terminate()
		exit := proc.wait()
		if !exit.Exited || exit.Code == 0 || exit.ProcessCloseErr != nil || exit.RetireErr != nil {
			t.Fatalf("terminated worker exit = %+v", exit)
		}
		if _, err := proc.next(ctx); !errors.Is(err, errSubagentProtocol) {
			t.Fatalf("terminated worker stream = %v, want missing-final protocol error", err)
		}
		if requests.Load() != 1 {
			t.Fatalf("terminated worker requests = %d", requests.Load())
		}
		subagentAcceptanceAssertEmpty(t, dirs)
	})

}
