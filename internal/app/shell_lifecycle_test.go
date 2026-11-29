package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
	"github.com/hypernewbie/psi/internal/tools"
)

type shellOutput struct {
	mu      sync.Mutex
	buffer  bytes.Buffer
	updates chan struct{}
}

func newShellOutput() *shellOutput { return &shellOutput{updates: make(chan struct{}, 1)} }

func (w *shellOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	n, err := w.buffer.Write(p)
	w.mu.Unlock()
	select {
	case w.updates <- struct{}{}:
	default:
	}
	return n, err
}

func (w *shellOutput) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buffer.String()
}

func (w *shellOutput) Len() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buffer.Len()
}

func (w *shellOutput) waitContainsFrom(t *testing.T, want string, offset int) {
	t.Helper()
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	for {
		text := w.String()
		if offset <= len(text) && strings.Contains(text[offset:], want) {
			return
		}
		select {
		case <-w.updates:
		case <-deadline.C:
			t.Fatalf("timeout waiting for %q after offset %d: %q", want, offset, text)
		}
	}
}

func (w *shellOutput) waitContains(t *testing.T, want string) {
	t.Helper()
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	for {
		if strings.Contains(w.String(), want) {
			return
		}
		select {
		case <-w.updates:
		case <-deadline.C:
			t.Fatalf("timeout waiting for %q: %q", want, w.String())
		}
	}
}

func startShellTestREPL(t *testing.T, r *runtime) (*os.File, *shellWriter, *terminal.Console, <-chan error) {
	t.Helper()
	in, input, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	out := &shellWriter{shellOutput: newShellOutput()}
	console := terminal.NewConsole(in, out)
	console.SizeFunc = func() (int, int) { return 80, 24 }
	finished := make(chan error, 1)
	go func() {
		err := r.repl(console)
		console.Close()
		_ = in.Close()
		finished <- err
		close(finished)
	}()
	t.Cleanup(func() {
		_ = input.Close()
		select {
		case <-finished:
		case <-time.After(8 * time.Second):
			t.Error("REPL did not release its console on fixture cleanup")
		}
	})
	return input, out, console, finished
}

func waitShellRepl(t *testing.T, finished <-chan error) error {
	t.Helper()
	select {
	case err := <-finished:
		return err
	case <-time.After(8 * time.Second):
		t.Fatal("REPL did not settle")
		return nil
	}
}

func waitShellSignal(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(8 * time.Second):
		t.Fatalf("timeout waiting for %s", label)
	}
}

func intPtr(value int) *int { return &value }

func shellMessages(store *session.Store) []*session.BashExecutionMessage {
	var out []*session.BashExecutionMessage
	for _, entry := range store.Entries() {
		if entry.Message != nil && entry.Message.Message.BashExecution != nil {
			out = append(out, entry.Message.Message.BashExecution)
		}
	}
	return out
}

func userMessages(store *session.Store) int {
	count := 0
	for _, entry := range store.Entries() {
		if entry.Message != nil && entry.Message.Message.Role == "user" {
			count++
		}
	}
	return count
}

type shellBlockingProvider struct {
	started chan struct{}
	once    sync.Once
	calls   atomic.Int32
}

func (p *shellBlockingProvider) Send(ctx context.Context, _ provider.Request, _ func(provider.Delta)) (*provider.Response, error) {
	p.calls.Add(1)
	p.once.Do(func() { close(p.started) })
	<-ctx.Done()
	return nil, ctx.Err()
}

func (p *shellBlockingProvider) CloseIdle() {}

type shellExitCase struct {
	name       string
	action     func(t *testing.T, input *os.File, signals chan os.Signal, output *shellWriter)
	wantErr    bool
	suspendErr bool
}

func waitShellMessages(t *testing.T, store *session.Store, want int) []*session.BashExecutionMessage {
	t.Helper()
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	for {
		messages := shellMessages(store)
		if len(messages) >= want {
			return messages
		}
		select {
		case <-time.After(10 * time.Millisecond):
		case <-deadline.C:
			t.Fatalf("timeout waiting for %d shell messages; got %d", want, len(messages))
		}
	}
}

func TestBangShellMVPLifecycle(t *testing.T) {
	t.Run("immediate fake runner saves once without provider", func(t *testing.T) {
		r := testRuntime(t)
		fake := &provider.Fake{}
		r.prov = fake
		var starts atomic.Int32
		r.shellRunner = func(_ context.Context, _ *tools.BashTool, _ string, onOutput func([]byte)) tools.BashRunResult {
			starts.Add(1)
			onOutput([]byte("M1_MARKER\n"))
			return tools.BashRunResult{Output: "M1_MARKER\n", ExitCode: intPtr(3)}
		}
		input, out, _, finished := startShellTestREPL(t, r)
		const command = "printf M1_MARKER; exit 3"
		if _, err := input.WriteString("!" + command + "\r"); err != nil {
			t.Fatal(err)
		}
		// Wait for settlement, not for the command echo or live output.
		out.waitContains(t, "(exit 3)")
		if _, err := input.WriteString("/quit\r"); err != nil {
			t.Fatal(err)
		}
		if err := waitShellRepl(t, finished); err != nil {
			t.Fatal(err)
		}
		if starts.Load() != 1 || len(fake.Calls) != 0 || userMessages(r.store) != 0 {
			t.Fatalf("starts=%d provider=%d users=%d", starts.Load(), len(fake.Calls), userMessages(r.store))
		}
		messages := shellMessages(r.store)
		if len(messages) != 1 {
			t.Fatalf("shell messages = %d", len(messages))
		}
		if messages[0].Command != command || messages[0].Output != "M1_MARKER\n" || messages[0].ExitCode == nil || *messages[0].ExitCode != 3 || messages[0].Cancelled {
			t.Fatalf("saved message = %+v", messages[0])
		}
	})

	t.Run("hotkeys and bridge readiness are fenced while the shell owns the runtime", func(t *testing.T) {
		owned := testRuntime(t)
		owned.state, owned.shellActive = StateIdle, true
		snap := bridgeSnapshot(owned)
		if snap.Compact.Idle || snap.Reload.Idle || !snap.Compact.HasPending {
			t.Fatalf("bridge readiness ignored shell ownership: %+v %+v", snap.Compact, snap.Reload)
		}
		r := testRuntime(t)
		r.authErr = nil
		started := make(chan struct{}, 1)
		cancelled := make(chan struct{}, 1)
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		r.shellRunner = func(ctx context.Context, _ *tools.BashTool, _ string, onOutput func([]byte)) tools.BashRunResult {
			started <- struct{}{}
			<-ctx.Done()
			cancelled <- struct{}{}
			<-release
			onOutput([]byte("HOTKEY_PARTIAL\n"))
			return tools.BashRunResult{Output: "HOTKEY_PARTIAL\n", Cancelled: true}
		}
		input, out, _, finished := startShellTestREPL(t, r)
		if _, err := input.WriteString("!sleep 30\r"); err != nil {
			t.Fatal(err)
		}
		waitShellSignal(t, started, "shell start")
		model, thinking := r.ov.Model, r.ov.Thinking
		if _, err := input.WriteString("\x10\x0c\x1b[Z"); err != nil {
			t.Fatal(err)
		}
		if _, err := input.WriteString("/bump\r"); err != nil {
			t.Fatal(err)
		}
		const refusal = "Finish or cancel the shell command"
		out.waitContains(t, refusal)
		refusalEnd := strings.Index(out.String(), refusal) + len(refusal)
		out.waitContainsFrom(t, "/bump", refusalEnd)
		if r.selector != nil || r.ov.Model != model || r.ov.Thinking != thinking {
			t.Fatalf("shell-owned hotkey mutated state: selector=%v model=%q thinking=%q", r.selector, r.ov.Model, r.ov.Thinking)
		}
		if _, err := input.WriteString("\x1b"); err != nil {
			t.Fatal(err)
		}
		waitShellSignal(t, cancelled, "shell cancellation")
		unblock()
		out.waitContains(t, "(cancelled)")
		if _, err := input.WriteString("\x03/quit\r"); err != nil {
			t.Fatal(err)
		}
		if err := waitShellRepl(t, finished); err != nil {
			t.Fatal(err)
		}
		if messages := shellMessages(r.store); len(messages) != 1 || !messages[0].Cancelled {
			t.Fatalf("hotkey shell message = %+v", messages)
		}
	})

	t.Run("exit paths cancel, join, consume the result, and append once", func(t *testing.T) {
		cases := []shellExitCase{
			{name: "quit", action: func(t *testing.T, input *os.File, _ chan os.Signal, _ *shellWriter) {
				if _, err := input.WriteString("/quit\r"); err != nil {
					t.Fatal(err)
				}
			}},
			{name: "eof", action: func(t *testing.T, input *os.File, _ chan os.Signal, _ *shellWriter) {
				_ = input.Close()
			}},
			{name: "ctrl-d", action: func(t *testing.T, input *os.File, _ chan os.Signal, _ *shellWriter) {
				if _, err := input.WriteString("\x04"); err != nil {
					t.Fatal(err)
				}
			}},
			{name: "shutdown", action: func(t *testing.T, _ *os.File, signals chan os.Signal, _ *shellWriter) {
				signals <- shellShutdownSignal
			}},
			{name: "terminal write failure", action: func(t *testing.T, input *os.File, _ chan os.Signal, output *shellWriter) {
				output.Fail()
				if _, err := input.WriteString("\x14"); err != nil {
					t.Fatal(err)
				}
			}, wantErr: true},
		}
		if shellSuspendCase != nil {
			cases = append(cases, *shellSuspendCase)
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := testRuntime(t)
				r.signals = make(chan os.Signal, 2)
				fake := &provider.Fake{}
				r.prov = fake
				started := make(chan struct{}, 1)
				cancelled := make(chan struct{}, 1)
				release := make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				var starts atomic.Int32
				r.shellRunner = func(ctx context.Context, _ *tools.BashTool, _ string, onOutput func([]byte)) tools.BashRunResult {
					starts.Add(1)
					started <- struct{}{}
					<-ctx.Done()
					cancelled <- struct{}{}
					<-release
					onOutput([]byte("PARTIAL\n"))
					return tools.BashRunResult{Output: "PARTIAL\n", Cancelled: true}
				}
				input, out, _, finished := startShellTestREPL(t, r)
				if _, err := input.WriteString("!sleep 30\r"); err != nil {
					t.Fatal(err)
				}
				waitShellSignal(t, started, "shell start")
				writer := out
				tc.action(t, input, r.signals, writer)
				waitShellSignal(t, cancelled, "shell cancellation")
				if tc.name == "quit" && !strings.Contains(out.String(), quitReleaseMarker) {
					t.Fatal("/quit cancelled the shell before restoring the terminal")
				}
				select {
				case err := <-finished:
					t.Fatalf("REPL returned before settlement: %v", err)
				default:
				}
				if len(shellMessages(r.store)) != 0 {
					t.Fatal("shell entry saved before settlement")
				}
				unblock()
				err := waitShellRepl(t, finished)
				if tc.wantErr || tc.suspendErr {
					if err == nil {
						t.Fatal("expected settlement error")
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if len(fake.Calls) != 0 || starts.Load() != 1 {
					t.Fatalf("provider=%d starts=%d", len(fake.Calls), starts.Load())
				}
				messages := shellMessages(r.store)
				if len(messages) != 1 || !messages[0].Cancelled || messages[0].Output != "PARTIAL\n" || messages[0].ExitCode != nil {
					t.Fatalf("cancelled message = %+v", messages)
				}
				if userMessages(r.store) != 0 {
					t.Fatal("cancellation wrote a user message")
				}
				if tc.name == "quit" {
					if _, tail, _ := strings.Cut(out.String(), quitReleaseMarker); tail != "" {
						t.Errorf("writes after terminal release: %q", tail)
					}
				}
			})
		}
	})

	t.Run("nil provider and registry still run a shell and refuse a prompt", func(t *testing.T) {
		r := testRuntime(t)
		r.prov, r.reg = nil, nil
		r.authErr = errors.New("unsupported imported model")
		var starts atomic.Int32
		r.shellRunner = func(_ context.Context, _ *tools.BashTool, _ string, onOutput func([]byte)) tools.BashRunResult {
			starts.Add(1)
			onOutput([]byte("NIL_PROVIDER_OK\n"))
			return tools.BashRunResult{Output: "NIL_PROVIDER_OK\n", ExitCode: intPtr(0)}
		}
		input, out, _, finished := startShellTestREPL(t, r)
		if _, err := input.WriteString("!marker\r"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, "NIL_PROVIDER_OK")
		if _, err := input.WriteString("ordinary prompt\r"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, "unsupported imported model")
		if _, err := input.WriteString("\x03/quit\r"); err != nil {
			t.Fatal(err)
		}
		if err := waitShellRepl(t, finished); err != nil {
			t.Fatal(err)
		}
		if starts.Load() != 1 || len(shellMessages(r.store)) != 1 || userMessages(r.store) != 0 {
			t.Fatalf("starts=%d shells=%d users=%d", starts.Load(), len(shellMessages(r.store)), userMessages(r.store))
		}
	})

	t.Run("failed durable append blocks later shells", func(t *testing.T) {
		r := testRuntime(t)
		var starts atomic.Int32
		r.shellRunner = func(_ context.Context, _ *tools.BashTool, _ string, onOutput func([]byte)) tools.BashRunResult {
			starts.Add(1)
			onOutput([]byte("SAVED_FIRST\n"))
			return tools.BashRunResult{Output: "SAVED_FIRST\n", ExitCode: intPtr(7)}
		}
		input, out, _, finished := startShellTestREPL(t, r)
		if _, err := input.WriteString("!first\r"); err != nil {
			t.Fatal(err)
		}
		// The live marker can arrive before the first append. Wait for the
		// settled exit row, then inject a fault into the next real append.
		out.waitContains(t, "(exit 7)")
		leaf := r.store.LeafID()
		r.store.FailWritesForTest(errors.New("shell session write failed"))
		if _, err := input.WriteString("!second\r"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, "UNSAVED")
		if r.store.WriteError() == nil {
			t.Fatal("append failure was not sticky")
		}
		if r.store.LeafID() != leaf {
			t.Fatal("failed append moved the leaf")
		}
		before := starts.Load()
		if _, err := input.WriteString("!third\r"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, "Finish or cancel the current operation")
		if starts.Load() != before {
			t.Fatal("blocked storage started another shell")
		}
		if _, err := input.WriteString("\x03/quit\r"); err != nil {
			t.Fatal(err)
		}
		_ = waitShellRepl(t, finished)
		if len(shellMessages(r.store)) != 1 {
			t.Fatalf("shell entries = %d", len(shellMessages(r.store)))
		}
	})
}

type shellWriter struct {
	*shellOutput
	fail atomic.Bool
}

func (w *shellWriter) Write(p []byte) (int, error) {
	if w.fail.Load() {
		return 0, fmt.Errorf("synthetic terminal write failure")
	}
	return w.shellOutput.Write(p)
}

func (w *shellWriter) Fail() { w.fail.Store(true) }

func TestBangShellModelConcurrency(t *testing.T) {
	t.Run("overlaps a model run and saves once at the boundary", func(t *testing.T) {
		// The editor echoes the command, so the output marker must not appear in it.
		const command = `printf '%s_%s\n' OVERLAP MARKER`
		const marker = "OVERLAP_MARKER"
		r := testRuntime(t)
		blocking := &shellBlockingProvider{started: make(chan struct{})}
		r.prov = blocking
		r.authErr = nil
		var starts atomic.Int32
		r.shellRunner = func(_ context.Context, _ *tools.BashTool, _ string, onOutput func([]byte)) tools.BashRunResult {
			starts.Add(1)
			onOutput([]byte(marker + "\n"))
			return tools.BashRunResult{Output: marker + "\n", ExitCode: intPtr(0)}
		}
		input, out, _, finished := startShellTestREPL(t, r)
		if _, err := input.WriteString("hold the run\r"); err != nil {
			t.Fatal(err)
		}
		waitShellSignal(t, blocking.started, "provider start")
		if _, err := input.WriteString("!" + command + "\r"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, marker)
		if starts.Load() != 1 {
			t.Fatalf("shell starts = %d, want 1", starts.Load())
		}
		if messages := shellMessages(r.store); len(messages) != 0 {
			t.Fatalf("shell was appended inside the model run: %+v", messages[0])
		}
		if _, err := input.WriteString("\x1b"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, "Request cancelled")
		waitShellMessages(t, r.store, 1)
		if _, err := input.WriteString("/quit\r"); err != nil {
			t.Fatal(err)
		}
		if err := waitShellRepl(t, finished); err != nil {
			t.Fatal(err)
		}
		messages := shellMessages(r.store)
		if len(messages) != 1 || messages[0].Command != command || messages[0].Output != marker+"\n" {
			t.Fatalf("saved shell messages = %+v", messages)
		}
		if userMessages(r.store) != 1 {
			t.Fatalf("user messages = %d, want 1", userMessages(r.store))
		}
	})

	t.Run("shell start and model finish order keeps progress separate", func(t *testing.T) {
		r := testRuntime(t)
		blocking := &shellBlockingProvider{started: make(chan struct{})}
		r.prov = blocking
		r.authErr = nil
		shellStarted, releaseShell := make(chan struct{}, 1), make(chan struct{})
		r.shellRunner = func(ctx context.Context, _ *tools.BashTool, _ string, onOutput func([]byte)) tools.BashRunResult {
			shellStarted <- struct{}{}
			select {
			case <-ctx.Done():
				return tools.BashRunResult{Cancelled: true}
			case <-releaseShell:
			}
			onOutput([]byte("SHELL_FIRST\n"))
			return tools.BashRunResult{Output: "SHELL_FIRST\n", ExitCode: intPtr(0)}
		}
		input, out, _, finished := startShellTestREPL(t, r)
		if _, err := input.WriteString("!sleep 30\r"); err != nil {
			t.Fatal(err)
		}
		waitShellSignal(t, shellStarted, "shell start")
		if _, err := input.WriteString("/not-a-command model while shell\r"); err != nil {
			t.Fatal(err)
		}
		waitShellSignal(t, blocking.started, "unknown slash text reaches provider during shell")
		if _, err := input.WriteString("QUEUE_FOR_DEQUEUE\r"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, "Steering: QUEUE_FOR_DEQUEUE")
		if _, err := input.WriteString("/dequeue\r"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, "Restored 1 queued message to editor")
		if _, err := input.WriteString("\x15"); err != nil {
			t.Fatal(err)
		}
		close(releaseShell)
		out.waitContains(t, "SHELL_FIRST")
		if messages := shellMessages(r.store); len(messages) != 0 {
			t.Fatalf("shell was appended before the model boundary: %+v", messages[0])
		}
		if _, err := input.WriteString("\x1b"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, "Request cancelled")
		waitShellMessages(t, r.store, 1)
		if _, err := input.WriteString("/quit\r"); err != nil {
			t.Fatal(err)
		}
		if err := waitShellRepl(t, finished); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a second active shell is refused with its draft restored", func(t *testing.T) {
		r := testRuntime(t)
		r.authErr = nil
		started := make(chan struct{}, 1)
		var starts atomic.Int32
		r.shellRunner = func(ctx context.Context, _ *tools.BashTool, _ string, _ func([]byte)) tools.BashRunResult {
			starts.Add(1)
			started <- struct{}{}
			<-ctx.Done()
			return tools.BashRunResult{Cancelled: true}
		}
		input, out, _, finished := startShellTestREPL(t, r)
		if _, err := input.WriteString("!first\r"); err != nil {
			t.Fatal(err)
		}
		waitShellSignal(t, started, "first shell start")
		if _, err := input.WriteString("!second\r"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, "Finish or cancel the running shell command")
		out.waitContains(t, "!second")
		if starts.Load() != 1 {
			t.Fatalf("second active shell started: %d starts", starts.Load())
		}
		if _, err := input.WriteString("\x15\x1b"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, "(cancelled)")
		if _, err := input.WriteString("/quit\r"); err != nil {
			t.Fatal(err)
		}
		if err := waitShellRepl(t, finished); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("pending append failure blocks later shells", func(t *testing.T) {
		r := testRuntime(t)
		blocking := &shellBlockingProvider{started: make(chan struct{})}
		r.prov = blocking
		r.authErr = nil
		var starts atomic.Int32
		r.shellRunner = func(_ context.Context, _ *tools.BashTool, _ string, onOutput func([]byte)) tools.BashRunResult {
			starts.Add(1)
			onOutput([]byte("PENDING_FAIL\n"))
			return tools.BashRunResult{Output: "PENDING_FAIL\n", ExitCode: intPtr(7)}
		}
		input, out, _, finished := startShellTestREPL(t, r)
		if _, err := input.WriteString("hold the run\r"); err != nil {
			t.Fatal(err)
		}
		waitShellSignal(t, blocking.started, "provider start")
		if _, err := input.WriteString("!printf PENDING_FAIL; exit 7\r"); err != nil {
			t.Fatal(err)
		}
		// Only the completed result shows an exit code; input echo and live
		// output can appear before the result enters the pending queue.
		out.waitContains(t, "(exit 7)")
		if messages := shellMessages(r.store); len(messages) != 0 {
			t.Fatalf("shell result was saved before the model settled: %+v", messages[0])
		}
		r.store.FailWritesForTest(errors.New("blocked pending append"))
		if _, err := input.WriteString("\x1b"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, "UNSAVED shell output")
		if len(shellMessages(r.store)) != 0 || r.store.WriteError() == nil {
			t.Fatal("failed pending append left a false durable shell entry")
		}
		if _, err := input.WriteString("!printf later\r"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, "Finish or cancel the current operation")
		if starts.Load() != 1 {
			t.Fatalf("later shell started after a storage failure: %d", starts.Load())
		}
		if _, err := input.WriteString("\x15/quit\r"); err != nil {
			t.Fatal(err)
		}
		if err := waitShellRepl(t, finished); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("escape cancels the model while the shell keeps running", func(t *testing.T) {
		r := testRuntime(t)
		blocking := &shellBlockingProvider{started: make(chan struct{})}
		r.prov = blocking
		r.authErr = nil
		shellStarted, shellCancelled := make(chan struct{}, 1), make(chan struct{}, 1)
		r.shellRunner = func(ctx context.Context, _ *tools.BashTool, _ string, _ func([]byte)) tools.BashRunResult {
			shellStarted <- struct{}{}
			<-ctx.Done()
			shellCancelled <- struct{}{}
			return tools.BashRunResult{Cancelled: true}
		}
		input, out, _, finished := startShellTestREPL(t, r)
		if _, err := input.WriteString("hold the run\r"); err != nil {
			t.Fatal(err)
		}
		waitShellSignal(t, blocking.started, "provider start")
		if _, err := input.WriteString("!sleep 30\r"); err != nil {
			t.Fatal(err)
		}
		waitShellSignal(t, shellStarted, "shell start")
		if _, err := input.WriteString("\x1b"); err != nil {
			t.Fatal(err)
		}
		out.waitContains(t, "Request cancelled")
		select {
		case <-shellCancelled:
			t.Fatal("escape cancelled the shell instead of the model")
		default:
		}
		if _, err := input.WriteString("/quit\r"); err != nil {
			t.Fatal(err)
		}
		if err := waitShellRepl(t, finished); err != nil {
			t.Fatal(err)
		}
		if messages := shellMessages(r.store); len(messages) != 1 || !messages[0].Cancelled {
			t.Fatalf("quit did not save the cancelled shell: %+v", messages)
		}
	})
}
