//go:build acceptance

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/managedproc"
	"github.com/hypernewbie/psi/internal/provider"
)

const subagentAcceptanceAuthSentinel = `{"local-openai":{"key":"synthetic-host-secret"}}`

type subagentAcceptanceDirs struct {
	home     string
	work     string
	agentDir string
	session  string
	config   string
	wantAuth string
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
		wantAuth: subagentAcceptanceAuthSentinel,
	}
	for _, dir := range []string{dirs.home, filepath.Join(dirs.home, "tmp"), dirs.work, dirs.agentDir, dirs.session, dirs.config} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dirs.agentDir, "auth.json"), []byte(dirs.wantAuth), 0o600); err != nil {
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

func subagentAcceptanceStart(t *testing.T, dirs subagentAcceptanceDirs, baseURL, id string) subagentStart {
	t.Helper()
	raw := `{"providers":{"local-openai":{"api":"openai-completions","apiKey":"synthetic-host-secret","baseUrl":"` + baseURL + `","models":[{"id":"qwen2.5-coder","contextWindow":32000,"maxTokens":4096}]}}}`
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
	start := subagentTestStart(id, subagentMaxDeadline.Milliseconds())
	start.Model = subagentStartModelFrom(providerModel("local-openai", meta))
	return start
}

type subagentAcceptanceProcess struct {
	*subagentProc
	t       *testing.T
	ctx     context.Context
	settled bool
	frames  chan subagentFrame
	readErr error // Published when frames closes.
}

func subagentAcceptanceLaunch(t *testing.T, binary string, dirs subagentAcceptanceDirs, start subagentStart) (*subagentAcceptanceProcess, context.Context) {
	t.Helper()
	models, err := config.LoadModels(filepath.Join(dirs.config, "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	meta, err := models.SelectModel(start.Model.Provider, start.Model.ID)
	if err != nil {
		t.Fatal(err)
	}
	parent := provider.NewCompletionsClient(meta.BaseURL, "synthetic-parent-key", 2, 0)
	t.Cleanup(parent.CloseIdle)
	selection := subagentSelection{
		subagentProfile: subagentProfile{cwd: dirs.work, agentDir: dirs.agentDir},
		models:          models, live: agent.LiveSettings{
			Model: providerModel(start.Model.Provider, meta), Thinking: start.Thinking,
			Overrides:   config.StartupOverrides{Provider: start.Model.Provider, Model: start.Model.ID},
			Provider:    parent,
			ServiceTier: provider.ServiceTierFast,
		},
	}
	client, request, err := selection.assignmentClient()
	if err != nil {
		t.Fatal(err)
	}
	if parent.MaxRetry != 2 || parent.HTTP.CheckRedirect != nil {
		client.CloseIdle()
		t.Fatal("researcher setup changed the parent retry or redirect policy")
	}
	request.System = config.RenderSections(subagentWorkerSections(dirs.work, start))
	request.Tools = subagentWorkerTools(start)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	proc, err := launchSubagentWorker(ctx, subagentLaunchSpec{Executable: binary, Dir: dirs.work, Start: start})
	if err != nil {
		client.CloseIdle()
		cancel()
		t.Fatalf("launch worker process: %v", err)
	}
	child := &subagentAcceptanceProcess{subagentProc: proc, t: t, ctx: ctx, frames: make(chan subagentFrame, subagentFrameQueue)}
	relayCtx, cancelRelay := context.WithCancel(ctx)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-proc.leaderDone:
		case <-proc.link.inputClosed:
		case <-relayCtx.Done():
		}
		cancelRelay()
	}()
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		defer close(child.frames)
		defer client.CloseIdle()
		for {
			frame, err := proc.next(ctx)
			if err != nil {
				child.readErr = err
				return
			}
			if frame.Request != nil {
				if err := sendSubagentCall(relayCtx, proc, client, request, frame.Request, nil); err != nil && relayCtx.Err() == nil {
					child.readErr = err
					return
				}
				continue
			}
			select {
			case child.frames <- frame:
			case <-ctx.Done():
				child.readErr = ctx.Err()
				return
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		if !child.settled {
			proc.terminate()
			proc.wait()
		}
		<-watchDone
		<-readDone
	})
	return child, ctx
}

func (p *subagentAcceptanceProcess) next(ctx context.Context) (subagentFrame, error) {
	select {
	case frame, ok := <-p.frames:
		if !ok {
			return subagentFrame{}, p.readErr
		}
		return frame, nil
	case <-ctx.Done():
		return subagentFrame{}, ctx.Err()
	}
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
	if string(authData) != dirs.wantAuth {
		t.Fatal("worker changed host credentials")
	}
}

func subagentAcceptanceStdio(t *testing.T, id string) (*subagentStdio, *subagentLink) {
	t.Helper()
	stdio, err := openSubagentStdio()
	if err != nil {
		t.Fatal(err)
	}
	link := newSubagentLink(id)
	if err := stdio.startPumps(link); err != nil {
		stdio.closeChild()
		_ = stdio.close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		link.closeInput()
		stdio.stopInput()
		stdio.closeChild()
		<-link.inputDone
		<-stdio.stdoutPumpDone()
		_ = stdio.close()
	})
	return stdio, link
}

func TestSubagentStartWriteRejectsClosedPeer(t *testing.T) {
	stdio, link := subagentAcceptanceStdio(t, "worker-closed-input")
	// No child owns stdin, so a start frame cannot be delivered.
	stdio.closeChild()
	_, err := link.writeFrame(t.Context(), []byte("start\n"))
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("start write to closed peer = %v, want pipe error", err)
	}
}

func TestSubagentInterruptedStartWriteSettles(t *testing.T) {
	stdio, link := subagentAcceptanceStdio(t, "worker-stalled-input")
	stdin, _ := stdio.childSpec()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := link.writeFrame(ctx, bytes.Repeat([]byte{'x'}, subagentMaxFrameBytes))
		result <- err
	}()
	// Read a byte to establish that the writer is active. The rest cannot fit
	// in the native pipe buffer; keep the peer open without draining it.
	if _, err := io.ReadFull(stdin, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := awaitSubagentWorker(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted start write = %v, want cancellation", err)
	}
	link.closeInput()
	stdio.stopInput()
	select {
	case <-link.inputDone:
		if link.inputErr == nil {
			t.Fatal("stalled write reported successful delivery")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("input pump did not stop with peer still open")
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

func TestSubagentSettlementNeedsCleanExit(t *testing.T) {
	for _, tc := range []struct {
		name string
		exit managedproc.Exit
		want string
	}{
		{"clean exit", managedproc.Exit{Exited: true}, subagentStatusCompleted},
		{"crash after final", managedproc.Exit{Exited: true, Code: 1, Err: errors.New("synthetic crash")}, subagentStatusFailed},
		{"unconfirmed exit", managedproc.Exit{Err: errors.New("synthetic wait failure")}, subagentStatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "researcher-exit"
			stdio, link := subagentAcceptanceStdio(t, id)
			_, stdout := stdio.childSpec()
			leaderDone := make(chan struct{})
			exits := make(chan managedproc.Exit, 1)
			proc := &subagentProc{stdio: stdio, link: link, leaderDone: leaderDone, exitCh: exits}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			for _, frame := range []any{
				subagentReadyFrame{Type: subagentFrameReady, Version: subagentProtocolVersion},
				subagentAcceptedFrame{Type: subagentFrameAccepted, ID: id},
				subagentFinalFrame{Type: subagentFrameFinal, ID: id, Status: subagentStatusCompleted, Text: "answer"},
			} {
				if _, err := stdout.Write(mustEncode(t, frame)); err != nil {
					t.Fatal(err)
				}
			}
			if err := stdout.Close(); err != nil {
				t.Fatal(err)
			}
			if frame, err := proc.next(ctx); err != nil || frame.Type != subagentFrameReady {
				t.Fatalf("missing ready frame: %v", err)
			}
			close(leaderDone)
			exits <- tc.exit
			final, settled := serveSubagent(ctx, proc, subagentBenchmarkProvider{}, provider.Request{}, func(subagentFrame) bool { return true })
			if final.Status != tc.want || settled != tc.exit.Exited {
				t.Fatalf("final status=%s settled=%v; want %s/%v", final.Status, settled, tc.want, tc.exit.Exited)
			}
		})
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

type subagentAcceptanceMessage struct {
	Role       string
	Content    string
	ToolCallID string `json:"tool_call_id"`
}

func subagentAcceptanceRequest(t *testing.T, body string, readGranted ...string) []subagentAcceptanceMessage {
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
	expected := append(readGranted, subagentReportToolName)
	if len(request.Tools) != len(expected) {
		t.Fatal("worker advertised the wrong tool count")
	}
	for i, tool := range request.Tools {
		if tool.Function.Name != expected[i] {
			t.Fatalf("worker advertised ungranted tool %s", tool.Function.Name)
		}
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
		var authenticated atomic.Int32
		var mu sync.Mutex
		var bodies []string
		server := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
			n := requests.Add(1)
			if r.Header.Get("Authorization") == "Bearer synthetic-host-secret" {
				authenticated.Add(1)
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
		if authenticated.Load() != 2 || requests.Load() != 2 {
			t.Fatalf("requests=%d authenticated=%d", requests.Load(), authenticated.Load())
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

	t.Run("forbidden call has no effect", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		marker := "acceptance-forbidden-marker"
		shellMarker := "acceptance-shell-marker"
		imagePath := filepath.Join(dirs.config, "fixture.png")
		writeAppFile(t, imagePath, "synthetic image bytes")
		imageArgs, err := json.Marshal(map[string]string{"path": imagePath})
		if err != nil {
			t.Fatal(err)
		}
		forbidden := subagentToolBatchRawSSE(t,
			subagentTestCall{"call_write", "write", `{"path":"` + marker + `","content":"forbidden"}`},
			subagentTestCall{"call_shell", "bash", `{"command":"echo forbidden > ` + shellMarker + `"}`},
			subagentTestCall{"call_nested", "agent_spawn", `{"task":"Forbidden nested assignment."}`},
			subagentTestCall{"call_image", "read", string(imageArgs)},
		)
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
				_, _ = io.WriteString(w, forbidden)
				return
			}
			if n == 2 {
				_, _ = io.WriteString(w, finalSSE)
				return
			}
			http.Error(w, "unexpected request", http.StatusBadRequest)
		})
		start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "worker-forbidden")
		start.Policy.Tools = []string{"read"}
		proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
		frames := subagentAcceptanceFrames(t, proc, ctx)
		exit := proc.wait()
		if !exit.Exited || exit.Code != 0 || exit.ProcessCloseErr != nil || exit.RetireErr != nil {
			t.Fatalf("forbidden-call worker exit = %+v", exit)
		}
		if requests.Load() != 2 {
			t.Fatalf("forbidden call requests = %d", requests.Load())
		}
		for _, path := range []string{marker, shellMarker} {
			if _, err := os.Stat(filepath.Join(dirs.work, path)); !os.IsNotExist(err) {
				t.Fatalf("forbidden tool produced a filesystem effect: %v", err)
			}
		}
		if len(frames) != 2 || frames[1].Status != subagentStatusCompleted || frames[1].Text != "answer after forbidden call" {
			t.Fatalf("forbidden call frames = %+v", frames)
		}
		mu.Lock()
		second := bodies[1]
		mu.Unlock()
		continued := subagentAcceptanceRequest(t, second, "read")
		ids := []string{"call_write", "call_shell", "call_nested", "call_image"}
		if len(continued) != 3+len(ids) {
			t.Fatal("second request omitted disabled-tool results")
		}
		for i, id := range ids {
			want := "Tool is not enabled in this session"
			if id == "call_image" {
				want = "read: the selected model does not support image input"
			}
			if got := continued[3+i]; got != (subagentAcceptanceMessage{Role: "tool", ToolCallID: id, Content: want}) {
				t.Errorf("missing refusal for %s: %+v", id, got)
			}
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
		if len(frames) != 2 || frames[1].Status != subagentStatusFailed || frames[1].Error != "researcher did not complete its assignment" {
			t.Fatalf("partial stream frames = %+v", frames)
		}
		subagentAcceptanceAssertEmpty(t, dirs)
	})

	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run("redirect "+strconv.Itoa(status), func(t *testing.T) {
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
				http.Redirect(w, r, target.URL+"/v1/chat/completions", status)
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
			if len(frames) != 2 || frames[1].Status != subagentStatusFailed || frames[1].Error != "researcher did not complete its assignment" {
				t.Fatalf("redirect frames = %+v", frames)
			}
			subagentAcceptanceAssertEmpty(t, dirs)
		})
	}

	t.Run("provider failures", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			status  int
			headers map[string]string
		}{
			{"unauthorized", http.StatusUnauthorized, nil},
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
				if len(frames) != 2 || frames[1].Status != subagentStatusFailed || frames[1].Error != "researcher did not complete its assignment" {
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
			if len(frames) != 2 || frames[1].Status != subagentStatusFailed || frames[1].Error != "researcher did not complete its assignment" {
				t.Fatalf("refusal frames = %+v", frames)
			}
			subagentAcceptanceAssertEmpty(t, dirs)
		})
	})

	t.Run("model server disconnects after receipt", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		var requests atomic.Int32
		server := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			_, _ = io.Copy(io.Discard, r.Body)
			peer, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error("could not close the model connection")
				return
			}
			_ = peer.Close()
		})
		start := subagentAcceptanceStart(t, dirs, server.URL+"/v1", "researcher-disconnected")
		proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
		frames := subagentAcceptanceFrames(t, proc, ctx)
		exit := proc.wait()
		if !exit.Exited || exit.Code == 0 || requests.Load() != 1 || len(frames) != 2 || frames[1].Status != subagentStatusFailed {
			t.Fatal("uncertain model delivery replayed or appeared successful")
		}
		subagentAcceptanceAssertEmpty(t, dirs)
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

	t.Run("corrupt product frame", func(t *testing.T) {
		dirs := subagentAcceptanceSetup(t)
		start := subagentAcceptanceStart(t, dirs, "http://127.0.0.1:1/v1", "worker-corrupt")
		valid := mustEncode(t, start)
		input := strings.Replace(string(valid), `"task":`, `"apiKey":"secret-sentinel","task":`, 1)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, binary, "--mode", "worker")
		command.Dir = dirs.work
		command.Env = appTestEnv(dirs.home, dirs.agentDir)
		command.Stdin = strings.NewReader(input)
		var stdout, stderr bytes.Buffer
		command.Stdout, command.Stderr = &stdout, &stderr
		err := command.Run()
		var exitErr *exec.ExitError
		if ctx.Err() != nil || !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			t.Fatalf("corrupt worker input exit = %v, want exit 1", err)
		}
		frames, decodeErr := decodeSubagentOutput(t, stdout.Bytes())
		if decodeErr != nil {
			t.Fatal("worker stdout was not protocol-only")
		}
		if len(frames) != 1 || frames[0].Type != subagentFrameReady {
			t.Fatalf("corrupt worker frames = %+v", frames)
		}
		if strings.Contains(stdout.String(), "secret-sentinel") || strings.Contains(stderr.String(), "secret-sentinel") {
			t.Fatal("worker echoed secret input")
		}
		subagentAcceptanceAssertEmpty(t, dirs)
	})
}
