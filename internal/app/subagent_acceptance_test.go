//go:build acceptance

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
)

const subagentAcceptanceAuthSentinel = `{"local-openai":{"key":"synthetic-host-secret"}}`

type subagentAcceptanceDirs struct {
	home     string
	work     string
	agentDir string
	session  string
	config   string
}

func subagentAcceptanceBinary(t *testing.T) string {
	t.Helper()
	binary := rpcTestBinary()
	if binary == "" {
		t.Skip("requires -psi-test-binary for the delivered executable")
	}
	absolute, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		t.Fatalf("delivered executable: %v", err)
	}
	if info.IsDir() {
		t.Fatalf("delivered executable is a directory: %s", absolute)
	}
	return absolute
}

func subagentAcceptanceSetup(t *testing.T) subagentAcceptanceDirs {
	t.Helper()
	root := t.TempDir()
	dirs := subagentAcceptanceDirs{
		home:     filepath.Join(root, "home"),
		work:     filepath.Join(root, "work"),
		agentDir: filepath.Join(root, "agent"),
		session:  filepath.Join(root, "sessions"),
		config:   filepath.Join(root, "config"),
	}
	for _, dir := range []string{dirs.home, filepath.Join(dirs.home, "tmp"), dirs.work, dirs.agentDir, dirs.session, dirs.config} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dirs.agentDir, "auth.json"), []byte(subagentAcceptanceAuthSentinel), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dirs.home)
	t.Setenv("PI_CODING_AGENT_DIR", dirs.agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", dirs.agentDir)
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", dirs.session)
	t.Setenv("TMPDIR", filepath.Join(dirs.home, "tmp"))
	t.Setenv("TMP", filepath.Join(dirs.home, "tmp"))
	t.Setenv("TEMP", filepath.Join(dirs.home, "tmp"))
	t.Setenv("OPENAI_API_KEY", "synthetic-host-secret")
	t.Setenv("ANTHROPIC_API_KEY", "synthetic-host-secret")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	return dirs
}

func subagentAcceptanceStart(t *testing.T, dirs subagentAcceptanceDirs, baseURL, id string, deadlineMs int64) subagentStart {
	t.Helper()
	raw := `{"providers":{"local-openai":{"api":"openai-completions","baseUrl":"` + baseURL + `","models":[{"id":"qwen2.5-coder","contextWindow":32000,"maxTokens":4096}]}}}`
	modelsPath := filepath.Join(dirs.config, "models.json")
	if err := os.WriteFile(modelsPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	models, err := config.LoadModels(modelsPath)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := models.SelectModel("local-openai", "qwen2.5-coder")
	if err != nil {
		t.Fatal(err)
	}
	startModel, err := subagentStartModelFrom("local-openai", meta, models.Providers["local-openai"])
	if err != nil {
		t.Fatalf("host model route rejected: %v", err)
	}
	start := subagentTestStart(baseURL, id, deadlineMs)
	start.Model = startModel
	return start
}

func subagentAcceptanceLaunch(t *testing.T, binary string, dirs subagentAcceptanceDirs, start subagentStart) (*subagentProc, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	proc, err := launchSubagentWorker(ctx, subagentLaunchSpec{Executable: binary, Dir: dirs.work, Start: start})
	if err != nil {
		cancel()
		t.Fatalf("launch worker process: %v", err)
	}
	t.Cleanup(func() {
		proc.terminate()
		proc.wait()
		cancel()
	})
	return proc, ctx
}

func subagentAcceptanceFrames(t *testing.T, proc *subagentProc, ctx context.Context) []subagentFrame {
	t.Helper()
	var frames []subagentFrame
	for {
		frame, err := proc.next(ctx)
		if err != nil {
			t.Fatalf("read worker frame: %v; frames=%+v", err, frames)
		}
		frames = append(frames, frame)
		if frame.Type == subagentFrameFinal {
			return frames
		}
	}
}

func subagentAcceptanceAssertEmpty(t *testing.T, dirs subagentAcceptanceDirs) {
	t.Helper()
	entries, err := os.ReadDir(dirs.work)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("worker workspace gained files: %v", entries)
	}
	sessionEntries, err := os.ReadDir(dirs.session)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessionEntries) != 0 {
		t.Fatalf("worker session directory is not empty: %v", sessionEntries)
	}
	agentEntries, err := os.ReadDir(dirs.agentDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(agentEntries) != 1 || agentEntries[0].Name() != "auth.json" {
		t.Fatalf("worker changed agent directory: %v", agentEntries)
	}
	authData, err := os.ReadFile(filepath.Join(dirs.agentDir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(authData) != subagentAcceptanceAuthSentinel {
		t.Fatal("worker changed host credentials")
	}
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
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := requests.Add(1)
			if _, present := r.Header["Authorization"]; present {
				authSeen.Store(true)
			}
			data, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, r.URL.Path+"\n"+string(data))
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			if n == 1 {
				_, _ = io.WriteString(w, reportSSE)
				return
			}
			_, _ = io.WriteString(w, finalSSE)
		}))
		defer server.Close()
		start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-acceptance", 10_000)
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
		if !strings.HasPrefix(first, "/v1/chat/completions\n") || !strings.HasPrefix(second, "/v1/chat/completions\n") {
			t.Fatalf("request URLs = %q, %q", strings.SplitN(first, "\n", 2)[0], strings.SplitN(second, "\n", 2)[0])
		}
		for _, marker := range []string{"role instructions marker", "context file marker", "task marker: summarize the supplied context", "Do not launch another Psi subagent by any means", "agent_report"} {
			if !strings.Contains(first, marker) {
				t.Errorf("first request missing %q: %s", marker, first)
			}
		}
		if !strings.Contains(first, strings.ReplaceAll(dirs.work, "\\", "/")) {
			t.Errorf("first request missing worker cwd %q: %s", dirs.work, first)
		}
		if strings.Contains(first, `"name":"read"`) || strings.Contains(first, `"name":"bash"`) || strings.Contains(first, `"name":"write"`) {
			t.Fatalf("worker request advertised unexpected tools: %s", first)
		}
		if strings.Contains(first, "synthetic-host-secret") || strings.Contains(second, "synthetic-host-secret") {
			t.Fatal("worker request included a host secret")
		}
		if !strings.Contains(second, "Report delivered to the parent.") {
			t.Fatalf("second request missing report result: %s", second)
		}
		subagentAcceptanceAssertEmpty(t, dirs)
	})

	t.Run("forbidden call has no effect", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		marker := filepath.Join(t.TempDir(), "acceptance-forbidden-marker")
		writeSSE := subagentToolCallSSE(t, "call_write", "write", map[string]any{"path": marker, "content": "forbidden"})
		finalSSE := subagentCompletionSSE("answer after forbidden call")
		var requests atomic.Int32
		var mu sync.Mutex
		var bodies []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			_, _ = io.WriteString(w, finalSSE)
		}))
		defer server.Close()
		start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-forbidden", 10_000)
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
		if !strings.Contains(second, "Tool is not enabled in this session") || !strings.Contains(second, `"tool_call_id":"call_write"`) {
			t.Fatalf("second request missing disabled tool result: %s", second)
		}
		subagentAcceptanceAssertEmpty(t, dirs)
	})

	t.Run("partial tool stream", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		partial, err := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{
				"index": 0, "id": "call_partial", "type": "function",
				"function": map[string]any{"name": subagentReportToolName, "arguments": `{"text":"partial`},
			}}}, "finish_reason": nil}},
		})
		if err != nil {
			t.Fatal(err)
		}
		partialSSE := "data: " + string(partial) + "\n\n"
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, partialSSE)
		}))
		defer server.Close()
		start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-partial", 5_000)
		proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
		frames := subagentAcceptanceFrames(t, proc, ctx)
		exit := proc.wait()
		if !exit.Exited || exit.Code == 0 {
			t.Fatalf("partial stream worker exit = %+v", exit)
		}
		if requests.Load() != 1 {
			t.Fatalf("partial stream requests = %d", requests.Load())
		}
		if len(frames) != 2 || frames[1].Type != subagentFrameFinal || frames[1].Status != subagentStatusFailed || frames[1].Text != "" {
			t.Fatalf("partial stream frames = %+v", frames)
		}
		for _, frame := range frames {
			if frame.Type == subagentFrameReport {
				t.Fatalf("partial tool call was dispatched: %+v", frames)
			}
		}
		subagentAcceptanceAssertEmpty(t, dirs)
	})

	t.Run("redirect", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		var targetRequests atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetRequests.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, subagentCompletionSSE("redirected answer"))
		}))
		defer target.Close()
		var redirectRequests atomic.Int32
		redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirectRequests.Add(1)
			http.Redirect(w, r, target.URL+"/v1/chat/completions", http.StatusTemporaryRedirect)
		}))
		defer redirect.Close()
		start := subagentAcceptanceStart(t, dirs, redirect.URL+"/v1", "worker-redirect", 5_000)
		proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
		frames := subagentAcceptanceFrames(t, proc, ctx)
		exit := proc.wait()
		if !exit.Exited || exit.Code == 0 {
			t.Fatalf("redirect worker exit = %+v", exit)
		}
		if redirectRequests.Load() != 1 || targetRequests.Load() != 0 {
			t.Fatalf("redirect requests=%d target requests=%d", redirectRequests.Load(), targetRequests.Load())
		}
		if len(frames) != 2 || frames[1].Status != subagentStatusFailed {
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
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					for name, value := range tc.headers {
						w.Header().Set(name, value)
					}
					http.Error(w, "synthetic provider failure", tc.status)
				}))
				defer server.Close()
				start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-provider-failure", 5_000)
				proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
				frames := subagentAcceptanceFrames(t, proc, ctx)
				exit := proc.wait()
				if !exit.Exited || exit.Code == 0 || exit.ProcessCloseErr != nil || exit.RetireErr != nil {
					t.Fatalf("provider failure worker exit = %+v", exit)
				}
				if requests.Load() != 1 {
					t.Fatalf("provider failure requests = %d", requests.Load())
				}
				if len(frames) != 2 || frames[1].Type != subagentFrameFinal || frames[1].Status != subagentStatusFailed || frames[1].Error == "" {
					t.Fatalf("provider failure frames = %+v", frames)
				}
				subagentAcceptanceAssertEmpty(t, dirs)
			})
		}
		t.Run("content filter refusal", func(t *testing.T) {
			dirs := subagentAcceptanceSetup(t)
			var requests atomic.Int32
			sse := subagentFinishReasonSSE("content_filter")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, sse)
			}))
			defer server.Close()
			start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-content-filter", 5_000)
			proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
			frames := subagentAcceptanceFrames(t, proc, ctx)
			exit := proc.wait()
			if !exit.Exited || exit.Code == 0 || exit.ProcessCloseErr != nil || exit.RetireErr != nil {
				t.Fatalf("refusal worker exit = %+v", exit)
			}
			if requests.Load() != 1 {
				t.Fatalf("refusal requests = %d", requests.Load())
			}
			if len(frames) != 2 || frames[1].Type != subagentFrameFinal || frames[1].Status != subagentStatusFailed || frames[1].Text != "" {
				t.Fatalf("refusal frames = %+v", frames)
			}
			subagentAcceptanceAssertEmpty(t, dirs)
		})
	})

	t.Run("host closes input", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		started := make(chan struct{})
		release := make(chan struct{})
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			close(started)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer func() {
			close(release)
			server.Close()
		}()
		start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-eof", 5_000)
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
		started := make(chan struct{})
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer func() {
			close(release)
			server.Close()
		}()
		start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-terminate", int64(subagentMaxDeadline/time.Millisecond))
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
		if !exit.Exited || exit.ProcessCloseErr != nil || exit.RetireErr != nil {
			t.Fatalf("terminated worker exit = %+v", exit)
		}
		if frame, err := proc.next(ctx); err == nil {
			t.Fatalf("terminated worker returned frame without final: %+v", frame)
		}
		subagentAcceptanceAssertEmpty(t, dirs)
	})

	t.Run("corrupt product frames", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		start := subagentAcceptanceStart(t, dirs, "http://127.0.0.1:1/v1", "worker-corrupt", 1000)
		valid := mustEncode(t, start)
		cases := map[string]string{
			"malformed":       "{\"type\":\"start\"\n",
			"unknown secret":  strings.Replace(string(valid), `"task":`, `"apiKey":"secret-sentinel","task":`, 1),
			"wrong version":   strings.Replace(string(valid), `"version":1`, `"version":2`, 1),
			"duplicate field": strings.Replace(string(valid), `"type":"start"`, `"type":"start","type":"start"`, 1),
		}
		for name, input := range cases {
			t.Run(name, func(t *testing.T) {
				command := exec.CommandContext(t.Context(), binary, "--mode", "worker")
				command.Dir = dirs.work
				command.Env = appTestEnv(dirs.home, dirs.agentDir)
				command.Stdin = strings.NewReader(input)
				var stdout, stderr bytes.Buffer
				command.Stdout, command.Stderr = &stdout, &stderr
				err := command.Run()
				if err == nil {
					t.Fatal("corrupt worker input exited successfully")
				}
				frames, decodeErr := decodeSubagentOutput(t, stdout.Bytes())
				if decodeErr != nil {
					t.Fatalf("worker stdout was not protocol-only: %v; stdout=%q stderr=%q", decodeErr, stdout.String(), stderr.String())
				}
				if len(frames) != 1 || frames[0].Type != subagentFrameReady {
					t.Fatalf("corrupt worker frames = %+v", frames)
				}
				if strings.Contains(stdout.String(), "secret-sentinel") {
					t.Fatal("worker echoed secret input on stdout")
				}
			})
		}
		subagentAcceptanceAssertEmpty(t, dirs)
	})
}
