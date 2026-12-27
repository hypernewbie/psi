//go:build unix

package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/term"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
	"github.com/hypernewbie/psi/internal/testutil/leakcheck"
)

func TestInlineProjectTrustPickerOffersPiChoices(t *testing.T) {
	for _, allow := range []bool{false, true} {
		name := "deny"
		if allow {
			name = "allow"
		}
		t.Run(name, func(t *testing.T) {
			home, work := t.TempDir(), t.TempDir()
			agentDir := filepath.Join(home, "agent")
			reviewSettings(t, agentDir, "http://127.0.0.1:1")
			writeAppFile(t, filepath.Join(work, ".pi", "SYSTEM.md"), "PROJECT_RESOURCE_CANARY")
			writeAppFile(t, filepath.Join(work, ".pi", "skills", "project", "SKILL.md"), "---\nname: project\ndescription: synthetic\n---\nPROJECT_SKILL_BODY")
			store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "synthetic trust fixture"}}); err != nil {
				t.Fatal(err)
			}
			q := startReviewPTY(t, home, work, agentDir, "--session", store.File())
			q.wait("Trust project folder?")
			if !allow {
				q.write("\x1b[B\x1b[B\x1b[B") // select "Do not trust"
			}
			q.write("\r")
			q.wait("esc interrupt")
			q.prompt()
			if allow {
				q.write("/skill:pro")
				q.waitScreen("/skill:project")
				q.prompt()
				if !strings.Contains(q.screen.Text(), "/skill:project") {
					t.Fatalf("trusted project skill was not loaded: %q", q.screen.Text())
				}
				q.write("\x03")
				q.prompt()
			} else {
				q.write("/skill:project\r")
				q.wait("skill \"project\" not found")
				// A refused idle skill restores the submitted draft; clear it
				// before quitting so /quit parses as a command.
				q.waitScreen("/skill:project")
				q.prompt()
				q.write("\x03")
				q.prompt()
			}
			if !allow {
				if strings.Contains(q.raw.String(), "PROJECT_RESOURCE_CANARY") || strings.Contains(q.raw.String(), "PROJECT_SKILL_BODY") {
					t.Fatal("project resources escaped the consent boundary")
				}
			}
			q.write("/quit\r")
			q.finish()
		})
	}
}

func TestProjectTrustLanguageFollowsConsent(t *testing.T) {
	for _, tc := range []struct {
		name         string
		deny         bool
		wantLanguage string
	}{
		{name: "accept project language", wantLanguage: config.LanguageEnglish},
		{name: "deny and restart", deny: true, wantLanguage: config.LanguageChinese},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, work := t.TempDir(), t.TempDir()
			agentDir := filepath.Join(home, "agent")
			server, requests := newLanguageProvider(t)
			reviewSettings(t, agentDir, server.URL)
			writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","language":"zh","compaction":{"enabled":false}}`)
			writeAppFile(t, filepath.Join(work, ".pi", "settings.json"), `{"language":"en"}`)

			q := startReviewPTY(t, home, work, agentDir, "--no-session")
			waitLanguageScreenMatch(t, q, regexp.MustCompile(`是\s*否\s*信\s*任\s*项\s*目\s*文\s*件\s*夹`))
			if tc.deny {
				q.write("\x1b[B\x1b[B\x1b[B")
				waitLanguageScreenMatch(t, q, regexp.MustCompile(`→\s*不\s*信\s*任`))
			}
			q.write("\r")
			waitLanguageEditorReady(t, q)
			q.write("first prompt\r")
			q.wait("LANG_DONE_1")
			waitLanguageEditorReady(t, q)
			q.write("/quit\r")
			q.finish()
			assertPromptLanguage(t, requests.system(t, 0), tc.wantLanguage)

			wantRequests := 1
			if tc.deny {
				wantRequests++
				q = startReviewPTY(t, home, work, agentDir, "--no-session")
				waitLanguageEditorReady(t, q)
				q.write("after restart\r")
				q.wait("LANG_DONE_2")
				waitLanguageEditorReady(t, q)
				q.write("/quit\r")
				q.finish()
				assertPromptLanguage(t, requests.system(t, 1), tc.wantLanguage)
			}
			server.Close()
			if got := requests.count(); got != wantRequests {
				t.Fatalf("provider requests = %d, want %d", got, wantRequests)
			}
		})
	}
}

// A folder is asked about once: the stored decision answers the next run.
func TestProjectTrustIsAskedOnceAndRemembered(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	writeAppFile(t, filepath.Join(work, ".pi", "SYSTEM.md"), "PROJECT_RESOURCE_CANARY")
	q := startReviewPTY(t, home, work, agentDir, "--no-session")
	q.wait("Trust project folder?")
	q.write("\r")
	q.wait("esc interrupt")
	q.write("/quit\r")
	q.finish()
	if _, err := os.Stat(filepath.Join(agentDir, "trust.json")); err != nil {
		t.Fatalf("trust decision was not stored: %v", err)
	}
	second := startReviewPTY(t, home, work, agentDir, "--no-session")
	second.prompt()
	if strings.Contains(second.screen.Text(), "Trust project folder?") {
		t.Fatalf("trust prompt appeared twice: %q", second.screen.Text())
	}
	second.write("/quit\r")
	second.finish()
}

// A folder without trust-requiring project resources is never asked about.
func TestProjectTrustIsNotAskedWithoutProjectResources(t *testing.T) {
	home := t.TempDir()
	work := filepath.Join(home, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	if err := os.MkdirAll(filepath.Join(home, ".agents", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agentDir, "--no-session")
	q.prompt()
	if strings.Contains(q.screen.Text(), "Trust project folder?") {
		t.Fatalf("trust prompt appeared without project resources: %q", q.screen.Text())
	}
	q.write("/quit\r")
	q.finish()
}

func TestStartupConfirmationPreservesPendingEditorInput(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	writeAppFile(t, filepath.Join(work, ".pi", "SYSTEM.md"), "PROJECT_RESOURCE_CANARY")
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "pending input fixture"}}); err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agentDir, "--session", store.File())
	q.wait("Trust project folder?")
	q.write("\x1b[B\x1b[B\x1b[B\r/quit\r") // one terminal write: consent first, next prompt input second
	q.wait("esc interrupt")
	q.finish()
	if strings.Contains(q.raw.String(), "PROJECT_RESOURCE_CANARY") {
		t.Fatal("untrusted resource was read or displayed")
	}
}

func TestStartupResumeUsesSearchableInlinePicker(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: session.DefaultSessionDir(work, agentDir), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "resume searchable marker"}}); err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agentDir, "--resume", "--deny-project")
	q.wait("Sessions ·")
	q.prompt()
	q.write("resume searchable marker")
	q.prompt()
	q.write("\r")
	q.wait("resume searchable marker")
	q.prompt()
	q.write("/quit\r")
	q.finish()
}

func TestExplicitSessionUsesStoredWorkspaceCwd(t *testing.T) {
	home, work, other := t.TempDir(), t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	store, err := session.New(session.OpenOptions{Cwd: other, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "workspace fixture"}}); err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agentDir, "--session", store.File(), "--deny-project")
	q.prompt()
	q.write("/session\r")
	q.wait("cwd " + other)
	if strings.Contains(q.screen.Text(), "Workspace confirmation") {
		t.Fatalf("explicit session did not use its stored cwd: %q", q.screen.Text())
	}
	q.write("/quit\r")
	q.finish()
	if err := store.TryLock(); err != nil {
		t.Fatalf("session lock leaked after exit: %v", err)
	}
	store.Unlock()
}

func TestMissingSessionCwdOffersCurrentDirectoryFallback(t *testing.T) {
	home, work, other := t.TempDir(), t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	store, err := session.New(session.OpenOptions{Cwd: other, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(agentMessageUser("missing cwd fixture")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(other); err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agentDir, "--session", store.File(), "--deny-project")
	q.wait("Session cwd not found")
	q.write("\x1b[A\r") // Select Yes; No is the default.
	q.prompt()
	q.write("/session\r")
	currentCwd, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	q.wait("cwd " + currentCwd)
	q.write("/quit\r")
	q.finish()
	if err := store.TryLock(); err != nil {
		t.Fatalf("session lock leaked after exit: %v", err)
	}
	store.Unlock()
}

func TestPickerSuspendResumePreservesQueryAndFocus(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	sessionDir := session.DefaultSessionDir(work, agentDir)
	var current *session.Store
	for _, prompt := range []string{"alpha session", "beta session"} {
		store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: sessionDir, AgentDir: agentDir, Persist: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: prompt}}); err != nil {
			t.Fatal(err)
		}
		current = store
	}
	q := startReviewPTY(t, home, work, agentDir, "--session", current.File())
	q.prompt()
	q.write("/resume\r")
	q.wait("Sessions · 2 matches")
	q.prompt()
	q.write("not-a-session")
	q.prompt()
	q.write("\x1a")
	q.wait("\x1b[?2004l")
	deadline := time.Now().Add(3 * time.Second)
	stopped := false
	for time.Now().Before(deadline) {
		out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(q.cmd.Process.Pid)).Output()
		if err == nil && len(out) > 0 && out[0] == 'T' {
			stopped = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !stopped {
		t.Fatal("picker suspension did not stop the process")
	}
	state, err := term.GetState(int(q.tty.Fd()))
	if err != nil || !sameTermState(state, q.original) {
		t.Fatalf("picker suspension did not restore terminal: %v", err)
	}
	if err := q.cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	q.wait("Sessions · 0 matches")
	q.prompt()
	if !strings.Contains(q.screen.Text(), "not-a-session") {
		t.Fatalf("picker query was lost on resume: %q", q.screen.Text())
	}
	q.write("\x1b")
	q.wait("/resume")
	q.prompt()
	q.write("\x03")
	q.prompt()
	q.write("/quit\r")
	q.finish()
}

func TestShutdownDuringPickerRestoresTerminal(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-session")
	q.prompt()
	q.write("/model\r")
	q.wait("Models ·")
	if err := q.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	q.finish()
}

func TestBootstrapConfigurationErrorRestoresTerminal(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	q := startReviewPTY(t, home, work, agentDir, "--provider", "not-a-provider")
	q.wait("unsupported provider")
	done := make(chan error, 1)
	go func() { done <- q.cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("invalid provider unexpectedly succeeded")
		}
	case <-time.After(8 * time.Second):
		q.cmd.Process.Kill()
		<-done
		t.Fatal("configuration error did not exit")
	}
	if goruntime.GOOS != "darwin" {
		state, err := term.GetState(int(q.tty.Fd()))
		if err != nil || !sameTermState(state, q.original) {
			t.Fatalf("configuration error left terminal raw: %v", err)
		}
	}
}

// A4-11: the session picker selects A → B → A across workspace sessions,
// stays bounded, and restores the submitted draft when it is cancelled.
func TestActualSessionPickerSelectsAndCancelsInWorkspace(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	dir := filepath.Join(home, "sessions")
	var files []string
	for _, prompt := range []string{"alpha synthetic prompt", "beta synthetic prompt", "gamma synthetic prompt"} {
		store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: dir, AgentDir: agentDir, Persist: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: prompt}}); err != nil {
			t.Fatal(err)
		}
		files = append(files, store.File())
	}
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--session", files[0])
	q.prompt()
	q.write("/resume\r")
	q.wait("Sessions ·")
	q.prompt()
	screen := q.screen.Text()
	if !strings.Contains(screen, "alpha synthetic prompt") || !strings.Contains(screen, "beta synthetic prompt") {
		t.Fatalf("session picker did not list the workspace sessions: %q", screen)
	}
	q.write("\x1b[B") // A → B
	q.prompt()
	q.write("\x1b[A") // B → A
	q.prompt()
	q.write("\x03") // cancel restores the submitted draft
	q.wait("/resume")
	q.prompt()
	if !strings.Contains(q.screen.Text(), "/resume") {
		t.Fatalf("cancelled session picker did not restore its draft: %q", q.screen.Text())
	}
	q.write("\x03")
	q.prompt()
	q.write("/quit\r")
	q.finish()
}

func testPickerConsole(t *testing.T) (*terminal.Console, *os.File, *terminalLifecycle, func()) {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	console := terminal.NewConsole(inR, io.Discard)
	console.SizeFunc = func() (int, int) { return 80, 24 }
	lifecycle := &terminalLifecycle{console: console, signals: make(chan os.Signal, 10)}
	cleanup := func() {
		console.Close()
		inR.Close()
		inW.Close()
	}
	return console, inW, lifecycle, cleanup
}

// The startup picker shares one coalescing resize owner. A redundant
// notification must not rebuild the picker or its retained rows, while a real
// geometry change still draws. The searchable picker has a byte-silent frame
// when nothing changed; choice pickers repaint a cursor mode every frame.
func TestResizeRedrawWaitPreservesSameSizePicker(t *testing.T) {
	t.Cleanup(func() {
		leakcheck.Verify(t)
	})
	console, _, _, cleanup := testPickerConsole(t)
	t.Cleanup(cleanup)

	width, height := 80, 24
	console.SizeFunc = func() (int, int) { return width, height }
	console.SetPickerRows([]string{"choice one", "choice two"})
	console.Draw()

	resizeWait := newResizeRedrawWait(console)
	t.Cleanup(resizeWait.Close)
	beforeWrites, _, beforeBytes, _ := console.FrameStats()

	resizeWait.Request()
	resizeWait.Fallback()
	console.Draw()
	writes, _, written, _ := console.FrameStats()
	if writes != beforeWrites || written != beforeBytes {
		t.Fatalf("same-size notification repainted the picker: writes %d→%d bytes %d→%d",
			beforeWrites, writes, beforeBytes, written)
	}

	width = 100
	resizeWait.Request()
	resizeWait.Fallback()
	console.Draw()
	writes, _, written, _ = console.FrameStats()
	if written == beforeBytes {
		t.Fatalf("real geometry change did not redraw the picker: bytes stayed %d", written)
	}
}

type resizeErrorWriter struct{ err error }

func (w *resizeErrorWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	return len(p), nil
}

func TestChoicePickerLiveReleasesOwnedInputBeforeTick(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	out := &notifyingBuffer{notify: make(chan struct{}, 1)}
	console := terminal.NewConsole(inR, out)
	console.SizeFunc = func() (int, int) { return 80, 24 }
	lifecycle := &terminalLifecycle{console: console, signals: make(chan os.Signal, 1)}
	t.Cleanup(func() {
		_ = inW.Close()
		console.Close()
		_ = inR.Close()
	})
	if _, err := inW.Write([]byte("\x1b[B")); err != nil {
		t.Fatal(err)
	}
	var input terminal.Input
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	select {
	case input = <-console.Inputs:
	case <-timer.C:
		t.Fatal("decoded arrow input did not arrive")
	}
	console.Pause()
	inputs := make(chan terminal.Input, 1)
	console.Inputs = inputs

	screen := newMCPPanelScreen(out)
	picker := &terminal.ChoicePicker{Title: "Release test", Options: []terminal.ChoiceOption{{Label: "One"}, {Label: "Two"}}}
	tick := make(chan time.Time, 1)
	checked := make(chan []byte, 1)
	done := make(chan error, 1)
	go func() {
		_, _, err := runChoicePickerLive(console, lifecycle, picker, true, tick, func() bool {
			select {
			case checked <- append([]byte(nil), input.Key...):
			default:
			}
			return false
		})
		done <- err
	}()
	inputs <- input
	waitMCPPanelScreen(t, screen, "picker moved selection", func(text string) bool {
		return mcpPanelSelectedOption(text, "Two")
	})
	tick <- time.Now()
	var held []byte
	timer.Reset(8 * time.Second)
	select {
	case held = <-checked:
	case <-timer.C:
		t.Fatal("refresh tick did not run")
	}
	for i, b := range held {
		if b != 0 {
			t.Fatalf("handled owned input byte %d survived until refresh tick: %q", i, held)
		}
	}
	inputs <- terminal.Input{Key: []byte("\x1b")}
	timer.Reset(8 * time.Second)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("picker exit error: %v", err)
		}
	case <-timer.C:
		t.Fatal("picker did not exit after Esc")
	}
}

func TestStartupPickerResizeReturnsWriteError(t *testing.T) {
	type result struct {
		cancelled bool
		err       error
	}
	for _, tc := range []struct {
		name string
		run  func(*terminal.Console, *terminalLifecycle) result
	}{
		{"choice", func(console *terminal.Console, lifecycle *terminalLifecycle) result {
			picker := &terminal.ChoicePicker{Options: []terminal.ChoiceOption{{Label: "Continue"}}}
			index, cancelled, err := runChoicePicker(console, lifecycle, picker)
			return result{cancelled && index == -1, err}
		}},
		{"session", func(console *terminal.Console, lifecycle *terminalLifecycle) result {
			selector := NewSelector([]session.SessionInfo{{ID: "synthetic"}}, "")
			selected, cancelled, err := runSessionPicker(console, lifecycle, selector)
			return result{cancelled && selected == nil, err}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, keepOpen, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			defer keepOpen.Close()
			out := &resizeErrorWriter{}
			console := terminal.NewConsole(in, out)
			defer console.Close()
			// Use synthetic input in the fake-clock bubble, with no pipe reads.
			console.Pause()
			synctest.Test(t, func(t *testing.T) {
				inputs := make(chan terminal.Input, 1)
				defer close(inputs)
				console.Inputs = inputs
				width := 80
				console.SizeFunc = func() (int, int) { return width, 24 }
				lifecycle := &terminalLifecycle{console: console, signals: make(chan os.Signal)}
				finished := make(chan result, 1)
				go func() { finished <- tc.run(console, lifecycle) }()
				synctest.Wait() // Initial draw succeeded and the picker is waiting for input.

				width = 60
				out.err = io.ErrClosedPipe
				inputs <- terminal.Input{Resize: true}
				select {
				case got := <-finished:
					if !got.cancelled || !errors.Is(got.err, io.ErrClosedPipe) {
						t.Fatalf("resize returned %+v; want cancellation with the write error", got)
					}
				case <-time.After(time.Second):
					t.Fatal("resize write failed to terminate the picker without further input")
				}
			})
		})
	}
}

func TestStartupPickerBootstrapSignal(t *testing.T) {
	t.Cleanup(func() {
		leakcheck.Verify(t)
	})

	t.Run("resize signal triggers redraw and remains active", func(t *testing.T) {
		redrawn := false
		done, err := handleBootstrapSignal(nil, syscall.SIGWINCH, func() { redrawn = true })
		if done || err != nil || !redrawn {
			t.Errorf("SIGWINCH: done=%v err=%v redrawn=%v", done, err, redrawn)
		}
	})

	t.Run("resume signal triggers redraw and remains active", func(t *testing.T) {
		redrawn := false
		done, err := handleBootstrapSignal(nil, syscall.SIGCONT, func() { redrawn = true })
		if done || err != nil || !redrawn {
			t.Errorf("SIGCONT: done=%v err=%v redrawn=%v", done, err, redrawn)
		}
	})

	t.Run("interrupt signal terminates without error", func(t *testing.T) {
		redrawn := false
		done, err := handleBootstrapSignal(nil, os.Interrupt, func() { redrawn = true })
		if !done || err != nil || redrawn {
			t.Errorf("SIGINT: done=%v err=%v redrawn=%v", done, err, redrawn)
		}
	})

	t.Run("shutdown signals terminate with error", func(t *testing.T) {
		for _, sig := range []os.Signal{syscall.SIGTERM, syscall.SIGHUP} {
			done, err := handleBootstrapSignal(nil, sig, func() {})
			if !done || err == nil || !strings.Contains(err.Error(), "startup interrupted by") {
				t.Errorf("%s: done=%v err=%v", sig, done, err)
			}
		}
	})

	t.Run("suspend signal with unavailable lifecycle returns error", func(t *testing.T) {
		done, err := handleBootstrapSignal(nil, syscall.SIGTSTP, func() {})
		if !done || err == nil || !strings.Contains(err.Error(), "terminal lifecycle unavailable") {
			t.Errorf("SIGTSTP without lifecycle: done=%v err=%v", done, err)
		}
	})

	t.Run("unhandled signal is ignored", func(t *testing.T) {
		redrawn := false
		done, err := handleBootstrapSignal(nil, syscall.SIGURG, func() { redrawn = true })
		if done || err != nil || redrawn {
			t.Errorf("SIGURG: done=%v err=%v redrawn=%v", done, err, redrawn)
		}
	})
}

func TestStartupPickerSessionNavigationAndPaging(t *testing.T) {
	t.Cleanup(func() {
		leakcheck.Verify(t)
	})

	makeSessions := func(n int) []session.SessionInfo {
		list := make([]session.SessionInfo, n)
		for i := 0; i < n; i++ {
			list[i] = session.SessionInfo{ID: fmt.Sprintf("session-%02d", i)}
		}
		return list
	}

	t.Run("selection navigation down and up", func(t *testing.T) {
		console, inW, lifecycle, cleanup := testPickerConsole(t)
		defer cleanup()

		selector := NewSelector(makeSessions(10), "")
		// Down twice, Up once, Enter -> should select index 1 (session-01)
		if _, err := inW.Write([]byte("\x1b[B\x1b[B\x1b[A\r")); err != nil {
			t.Fatal(err)
		}

		selected, cancelled, err := runSessionPicker(console, lifecycle, selector)
		if err != nil || cancelled || selected == nil {
			t.Fatalf("runSessionPicker failed: cancelled=%v err=%v", cancelled, err)
		}
		if selected.ID != "session-01" {
			t.Errorf("selected ID = %q, want session-01", selected.ID)
		}
	})

	t.Run("selection navigation down and up with application keypad sequences", func(t *testing.T) {
		console, inW, lifecycle, cleanup := testPickerConsole(t)
		defer cleanup()

		selector := NewSelector(makeSessions(10), "")
		// Down twice with \x1bOB, Up once with \x1bOA, Enter -> should select index 1 (session-01)
		if _, err := inW.Write([]byte("\x1bOB\x1bOB\x1bOA\r")); err != nil {
			t.Fatal(err)
		}

		selected, cancelled, err := runSessionPicker(console, lifecycle, selector)
		if err != nil || cancelled || selected == nil {
			t.Fatalf("runSessionPicker failed: cancelled=%v err=%v", cancelled, err)
		}
		if selected.ID != "session-01" {
			t.Errorf("selected ID = %q, want session-01", selected.ID)
		}
	})

	t.Run("paging with page down and page up prevpage", func(t *testing.T) {
		console, inW, lifecycle, cleanup := testPickerConsole(t)
		defer cleanup()

		selector := NewSelector(makeSessions(20), "")
		// Page down (\x1b[6~), then page up / prevpage (\x1b[5~), down (\x1b[B), Enter
		if _, err := inW.Write([]byte("\x1b[6~\x1b[5~\x1b[B\r")); err != nil {
			t.Fatal(err)
		}

		selected, cancelled, err := runSessionPicker(console, lifecycle, selector)
		if err != nil || cancelled || selected == nil {
			t.Fatalf("runSessionPicker failed: cancelled=%v err=%v", cancelled, err)
		}
		if selected.ID != "session-01" {
			t.Errorf("selected ID = %q, want session-01 after paging and down", selected.ID)
		}
	})

	t.Run("search query typing and filter match", func(t *testing.T) {
		console, inW, lifecycle, cleanup := testPickerConsole(t)
		defer cleanup()

		selector := NewSelector(makeSessions(20), "")
		// Type query "session-15" then Enter
		if _, err := inW.Write([]byte("session-15\r")); err != nil {
			t.Fatal(err)
		}

		selected, cancelled, err := runSessionPicker(console, lifecycle, selector)
		if err != nil || cancelled || selected == nil {
			t.Fatalf("runSessionPicker failed: cancelled=%v err=%v", cancelled, err)
		}
		if selected.ID != "session-15" {
			t.Errorf("selected ID = %q, want session-15", selected.ID)
		}
	})

	t.Run("cancellation with escape", func(t *testing.T) {
		console, inW, lifecycle, cleanup := testPickerConsole(t)
		defer cleanup()

		selector := NewSelector(makeSessions(5), "")
		if _, err := inW.Write([]byte("\x1b")); err != nil {
			t.Fatal(err)
		}

		selected, cancelled, err := runSessionPicker(console, lifecycle, selector)
		if err != nil || !cancelled || selected != nil {
			t.Fatalf("expected cancel: cancelled=%v err=%v selected=%v", cancelled, err, selected)
		}
	})

	t.Run("cancellation with ctrl-c", func(t *testing.T) {
		console, inW, lifecycle, cleanup := testPickerConsole(t)
		defer cleanup()

		selector := NewSelector(makeSessions(5), "")
		if _, err := inW.Write([]byte{3}); err != nil {
			t.Fatal(err)
		}

		selected, cancelled, err := runSessionPicker(console, lifecycle, selector)
		if err != nil || !cancelled || selected != nil {
			t.Fatalf("expected cancel: cancelled=%v err=%v selected=%v", cancelled, err, selected)
		}
	})

	t.Run("shutdown signal terminates picker with error", func(t *testing.T) {
		console, _, lifecycle, cleanup := testPickerConsole(t)
		defer cleanup()

		selector := NewSelector(makeSessions(5), "")
		lifecycle.signals <- syscall.SIGTERM

		selected, cancelled, err := runSessionPicker(console, lifecycle, selector)
		if err == nil || !cancelled || selected != nil {
			t.Fatalf("expected shutdown error: cancelled=%v err=%v", cancelled, err)
		}
	})
}

func TestStartupPickerChoiceNavigationAndSignals(t *testing.T) {
	t.Cleanup(func() {
		leakcheck.Verify(t)
	})

	makeChoicePicker := func(count int, initial int) *terminal.ChoicePicker {
		options := make([]terminal.ChoiceOption, count)
		for i := 0; i < count; i++ {
			options[i] = terminal.ChoiceOption{
				Label:       fmt.Sprintf("Choice %d", i),
				Description: fmt.Sprintf("Description for %d", i),
			}
		}
		return &terminal.ChoicePicker{
			Title:    "Confirm",
			Options:  options,
			Selected: initial,
		}
	}

	t.Run("navigation down and enter selects item", func(t *testing.T) {
		console, inW, lifecycle, cleanup := testPickerConsole(t)
		defer cleanup()

		picker := makeChoicePicker(3, 0)
		if _, err := inW.Write([]byte("\x1b[B\r")); err != nil {
			t.Fatal(err)
		}

		idx, cancelled, err := runChoicePicker(console, lifecycle, picker)
		if err != nil || cancelled {
			t.Fatalf("runChoicePicker failed: cancelled=%v err=%v", cancelled, err)
		}
		if idx != 1 {
			t.Errorf("selected index = %d, want 1", idx)
		}
	})

	t.Run("paging with page down and page up", func(t *testing.T) {
		console, inW, lifecycle, cleanup := testPickerConsole(t)
		defer cleanup()

		picker := makeChoicePicker(10, 0)
		// Page down (\x1b[6~ moves +5), Page up (\x1b[5~ moves -5), Down (\x1b[B moves +1), Enter
		if _, err := inW.Write([]byte("\x1b[6~\x1b[5~\x1b[B\r")); err != nil {
			t.Fatal(err)
		}

		idx, cancelled, err := runChoicePicker(console, lifecycle, picker)
		if err != nil || cancelled {
			t.Fatalf("runChoicePicker failed: cancelled=%v err=%v", cancelled, err)
		}
		if idx != 1 {
			t.Errorf("selected index = %d, want 1", idx)
		}
	})

	t.Run("application keypad navigation down and up selects item", func(t *testing.T) {
		console, inW, lifecycle, cleanup := testPickerConsole(t)
		defer cleanup()

		picker := makeChoicePicker(3, 0)
		if _, err := inW.Write([]byte("\x1bOB\x1bOB\x1bOA\r")); err != nil {
			t.Fatal(err)
		}

		idx, cancelled, err := runChoicePicker(console, lifecycle, picker)
		if err != nil || cancelled {
			t.Fatalf("runChoicePicker failed: cancelled=%v err=%v", cancelled, err)
		}
		if idx != 1 {
			t.Errorf("selected index = %d, want 1", idx)
		}
	})

	t.Run("escape cancels choice", func(t *testing.T) {
		console, inW, lifecycle, cleanup := testPickerConsole(t)
		defer cleanup()

		picker := makeChoicePicker(3, 0)
		if _, err := inW.Write([]byte("\x1b")); err != nil {
			t.Fatal(err)
		}

		idx, cancelled, err := runChoicePicker(console, lifecycle, picker)
		if err != nil || !cancelled || idx != -1 {
			t.Fatalf("expected cancel: idx=%d cancelled=%v err=%v", idx, cancelled, err)
		}
	})

	t.Run("queued shutdown cancels a buffered confirmation", func(t *testing.T) {
		console, _, lifecycle, cleanup := testPickerConsole(t)
		defer cleanup()

		// Queue events directly so their order does not depend on the pipe reader.
		console.Pause()
		inputs := make(chan terminal.Input, 1)
		console.Inputs = inputs
		inputs <- terminal.Input{Key: []byte("\r")}
		lifecycle.signals <- syscall.SIGWINCH
		lifecycle.signals <- syscall.SIGTERM

		idx, cancelled, err := runChoicePickerWithViewport(console, lifecycle, makeChoicePicker(3, 0), true)
		if !errors.Is(err, errTerminalShutdown) || !cancelled || idx != -1 {
			t.Fatalf("expected shutdown without confirmation: idx=%d cancelled=%v err=%v", idx, cancelled, err)
		}
	})
}

func TestStartupPickerInputEOFReturnsThroughLifecycleCleanup(t *testing.T) {
	t.Cleanup(func() {
		leakcheck.Verify(t)
	})
	input, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	console := terminal.NewConsole(input, io.Discard)
	console.SizeFunc = func() (int, int) { return 80, 24 }
	defer console.Close()
	defer input.Close()
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	lifecycle := &terminalLifecycle{console: console, signals: make(chan os.Signal, 1)}
	selector := NewSelector([]session.SessionInfo{{ID: "synthetic"}}, "")
	_, cancelled, err := runSessionPicker(console, lifecycle, selector)
	if err == nil || !cancelled {
		t.Fatalf("input EOF did not cancel startup picker: cancelled=%v err=%v", cancelled, err)
	}
}
