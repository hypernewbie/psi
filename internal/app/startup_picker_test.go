//go:build unix

package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/term"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
	"github.com/hypernewbie/psi/internal/testutil"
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
			server, requests := newLanguageProvider(t)
			reviewSettings(t, agentDir, server.URL)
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
			waitLanguageEditorReady(t, q)
			if allow {
				q.write("/skill:pro")
				q.waitScreen("/skill:project")
				q.write("\x03")
				q.waitScreenGone("/skill:pro")
			}
			q.write("/skill:project\r")
			if !allow {
				q.wait(`Skill "project" unavailable; skipped.`)
			}
			q.wait("LANG_DONE_1")
			waitLanguageEditorReady(t, q)
			q.write("/quit\r")
			q.finish()
			if requests.count() != 1 {
				t.Fatalf("provider requests = %d, want one", requests.count())
			}
			body := string(requests.body(t, 0))
			if !strings.Contains(body, "/skill:project") || strings.Contains(body, "unavailable; skipped") {
				t.Fatal("request lost the authored text or included a warning")
			}
			for _, canary := range []string{"PROJECT_RESOURCE_CANARY", "PROJECT_SKILL_BODY"} {
				if strings.Contains(body, canary) != allow || !allow && strings.Contains(q.raw.String(), canary) {
					t.Fatalf("project consent %v not respected for %s", allow, canary)
				}
			}
		})
	}
}

func TestProjectTrustDisclosesServerStartup(t *testing.T) {
	for _, language := range []string{config.LanguageEnglish, config.LanguageChinese} {
		t.Run(language, func(t *testing.T) {
			work, agentDir := t.TempDir(), t.TempDir()
			writeAppFile(t, filepath.Join(work, ".pi", "mcp.json"), `{}`)
			var output strings.Builder
			console, in, lifecycle, cleanup := testPickerConsoleWithOutput(t, &output)
			t.Cleanup(cleanup)
			console.SetPresentation(terminal.PresentationSnapshot{Language: language})
			if _, err := io.WriteString(in, "\x03"); err != nil {
				t.Fatal(err)
			}
			decision, err := resolveProjectTrust(Options{}, work, agentDir, config.Settings{}, console, lifecycle)
			if err != nil || decision.allowsResources() {
				t.Fatalf("cancelled trust: decision=%v, err=%v", decision, err)
			}
			// The context row is clipped, not wrapped. Check the rendered
			// prompt rather than just the catalog entry.
			warning := "start project MCP servers"
			if language == config.LanguageChinese {
				warning = "启动项目 MCP 服务器"
			}
			if !strings.Contains(output.String(), warning) {
				t.Error("80-column trust prompt hides project MCP startup")
			}
		})
	}
}

func TestChineseTrustRequiresVisibleChoice(t *testing.T) {
	const down = "\x1b[B"
	for _, tc := range []struct {
		name          string
		width, height int
		keys          string
		wantApproval  bool
	}{
		// Ctrl+C cancels only after Enter fails to confirm a hidden choice.
		// Nine columns show the pointer and 信任 but hide （仅本会话）.
		{"clipped session-only label", 9, 24, down + down + "\r\x03", false},
		{"hidden persistent choice", 80, 5, "\r\x03", false},
		{"visible session-only approval", 24, 12, down + down + "\r", true},
		{"visible session-only denial", 24, 12, strings.Repeat(down, 4) + "\r", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work, agentDir := t.TempDir(), t.TempDir()
			writeAppFile(t, filepath.Join(work, ".pi", "settings.json"), `{}`)
			console, in, lifecycle, cleanup := testPickerConsole(t)
			t.Cleanup(cleanup)
			console.SizeFunc = func() (int, int) { return tc.width, tc.height }
			console.SetPresentation(terminal.PresentationSnapshot{Language: config.LanguageChinese})
			if _, err := io.WriteString(in, tc.keys); err != nil {
				t.Fatal(err)
			}
			// EOF fails the test if Enter did not accept a visible choice.
			if err := in.Close(); err != nil {
				t.Fatal(err)
			}
			got, err := resolveProjectTrust(Options{}, work, agentDir, config.Settings{DefaultProjectTrust: "ask"}, console, lifecycle)
			if err != nil || got.allowsResources() != tc.wantApproval {
				t.Fatalf("trust = %v, %v; want approval=%v", got, err, tc.wantApproval)
			}
			if _, err := os.Lstat(newProjectTrustStore(agentDir).path); !os.IsNotExist(err) {
				t.Fatalf("cancelled or session-only choice must not create trust.json: %v", err)
			}
		})
	}
}

func TestProjectResourceLookupFailureRequiresTrust(t *testing.T) {
	for _, resource := range []string{".pi/settings.json", ".agents/skills"} {
		t.Run(resource, func(t *testing.T) {
			work, agentDir := t.TempDir(), t.TempDir()
			path := filepath.Join(work, resource)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(path, path); err != nil {
				t.Fatal(err)
			}
			// Headless mode denies both skipped and unanswered prompts.
			// Exercise the interactive path to prove discovery actually asks.
			console, in, lifecycle, cleanup := testPickerConsole(t)
			defer cleanup()
			if _, err := io.WriteString(in, "\r\x03"); err != nil {
				t.Fatal(err)
			}
			user := config.Settings{DefaultProjectTrust: "ask"}
			decision, err := resolveProjectTrust(Options{}, work, agentDir, user, console, lifecycle)
			if err != nil || !decision.allowsResources() {
				t.Fatalf("approval after failed lookup = %v, %v", decision, err)
			}
			if trusted, _, ok := savedTrust(t, newProjectTrustStore(agentDir), work); !ok || !trusted {
				t.Fatal("lookup error bypassed the trust prompt")
			}
		})
	}
}

func TestProjectTrustLanguageFollowsConsent(t *testing.T) {
	for _, tc := range []struct {
		name         string
		deny         bool
		wantLanguage string
	}{
		{name: "accept and restart", wantLanguage: config.LanguageEnglish},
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

			// A saved approval or denial must answer the next startup
			// without input and select the same prompt language.
			q = startReviewPTY(t, home, work, agentDir, "--no-session")
			waitLanguageEditorReady(t, q)
			q.write("after restart\r")
			q.wait("LANG_DONE_2")
			waitLanguageEditorReady(t, q)
			q.write("/quit\r")
			q.finish()
			server.Close()
			assertPromptLanguage(t, requests.system(t, 1), tc.wantLanguage)
			if got := requests.count(); got != 2 {
				t.Fatalf("provider requests = %d, want 2", got)
			}
		})
	}
}

func TestReloadDoesNotTransferSessionApproval(t *testing.T) {
	home, work, replacement := t.TempDir(), t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	server, requests := newLanguageProvider(t)
	reviewSettings(t, agentDir, server.URL)
	writeAppFile(t, filepath.Join(work, ".pi", "APPEND_SYSTEM.md"), "ORIGINAL_PROJECT")
	writeAppFile(t, filepath.Join(replacement, ".pi", "APPEND_SYSTEM.md"), "REPLACEMENT_PROJECT")
	writeAppFile(t, filepath.Join(replacement, ".pi", "settings.json"), `{"language":"zh"}`)
	link := filepath.Join(home, "workspace")
	if err := os.Symlink(work, link); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "session.jsonl")
	writePickerSessionHeader(t, path, session.SessionHeader{
		Type: "session", Version: new(session.CurrentSessionVersion), ID: "existing",
		Timestamp: "2026-01-01T00:00:00Z", Cwd: link,
	})
	q := startReviewPTY(t, home, work, agentDir, "--session", path, "--no-session")
	q.waitScreen("Enter confirm")
	q.write("\x1b[B\x1b[B")
	q.waitScreen("→   Trust (this session only)")
	q.write("\r")
	waitLanguageEditorReady(t, q)
	q.write("before reload\r")
	q.wait("LANG_DONE_1")
	waitLanguageEditorReady(t, q)
	if !strings.Contains(requests.system(t, 0), "ORIGINAL_PROJECT") {
		t.Fatal("session approval did not load the original instructions")
	}
	// Switch the session's stored path without changing the process cwd.
	if err := os.Symlink(replacement, link+".next"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(link+".next", link); err != nil {
		t.Fatal(err)
	}
	q.write("/reload\r")
	q.wait("Reloaded themes")
	waitLanguageEditorReady(t, q)
	q.write("after reload\r")
	q.wait("LANG_DONE_2")
	waitLanguageEditorReady(t, q)
	q.write("/quit\r")
	q.finish()
	system := requests.system(t, 1)
	if strings.Contains(system, "REPLACEMENT_PROJECT") || strings.Contains(system, "ORIGINAL_PROJECT") {
		t.Error("reload retained or transferred protected instructions after a workspace redirect")
	}
	assertPromptLanguage(t, system, config.LanguageEnglish)
}

// Skipping the startup prompt is not approval. Saving a decision with
// /trust applies it on restart, not when the current session reloads.
func TestProjectTrustSkippedUntilRestart(t *testing.T) {
	home := t.TempDir()
	work := filepath.Join(home, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	agentDir := filepath.Join(home, "agent")
	server, requests := newLanguageProvider(t)
	reviewSettings(t, agentDir, server.URL)
	if err := os.MkdirAll(filepath.Join(home, ".agents", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agentDir, "--no-session")
	waitLanguageEditorReady(t, q)
	writeAppFile(t, filepath.Join(work, ".pi", "settings.json"), `{"language":"zh"}`)
	writeAppFile(t, filepath.Join(work, ".pi", "APPEND_SYSTEM.md"), "LATE_PROJECT_PROMPT")
	writeAppFile(t, filepath.Join(work, "AGENTS.md"), "LATE_CONTEXT")
	q.write("/trust\r")
	q.wait("Project trust")
	q.write("\r")
	q.wait("Saved trust decision: trusted")
	waitLanguageEditorReady(t, q)
	q.write("/reload\r")
	q.wait("Reloaded themes")
	waitLanguageEditorReady(t, q)
	q.write("after reload\r")
	q.wait("LANG_DONE_1")
	waitLanguageEditorReady(t, q)
	q.write("/quit\r")
	q.finish()
	first := requests.system(t, 0)
	if !strings.Contains(first, "LATE_CONTEXT") || strings.Contains(first, "LATE_PROJECT_PROMPT") {
		t.Error("reload must refresh ordinary context but exclude newly added protected instructions")
	}
	assertPromptLanguage(t, first, config.LanguageEnglish)

	q = startReviewPTY(t, home, work, agentDir, "--no-session")
	waitLanguageEditorReady(t, q)
	q.write("after restart\r")
	q.wait("LANG_DONE_2")
	waitLanguageEditorReady(t, q)
	q.write("/quit\r")
	q.finish()
	second := requests.system(t, 1)
	assertPromptLanguage(t, second, config.LanguageChinese)
	if !strings.Contains(second, "LATE_PROJECT_PROMPT") {
		t.Fatal("restart did not apply the saved trust decision")
	}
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

func TestEmptySessionDirectoryUsesConsentedLanguage(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"language":"en"}`)
	writeAppFile(t, filepath.Join(work, ".pi", "settings.json"), `{"language":"zh"}`)
	dir := filepath.Join(home, "sessions\nempty")
	for _, tc := range []struct {
		flag, want string
	}{
		{"--continue", fmt.Sprintf("在 %q 中找不到会话", dir)},
		{"--resume", fmt.Sprintf("在 %q 中找不到会话", dir)},
		{"--session=absent", fmt.Sprintf(`找不到会话 "absent"（目录：%q）`, dir)},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			q := startReviewPTY(t, home, work, agentDir, "--approve", "--session-dir", dir, tc.flag)
			q.wait(tc.want)
			q.finishExitCode(1)
		})
	}
}

func TestStartupResumeUsesSearchableInlinePicker(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	for _, prompt := range []string{"resume searchable marker", "another conversation"} {
		store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: session.DefaultSessionDir(work, agentDir), AgentDir: agentDir, Persist: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AppendMessage(agentMessageUser(prompt)); err != nil {
			t.Fatal(err)
		}
	}
	q := startReviewPTY(t, home, work, agentDir, "--resume", "--deny-project")
	q.waitScreen("Sessions · 2 matches")
	// Search includes the working directory, which contains the test name.
	q.write("searchable marker")
	q.waitScreen("Sessions · 1 matches")
	q.waitScreen("›   resume searchable marker")
	q.write("\r")
	waitScreenState(q, "selected conversation in editor", func(screen *testutil.VTModel) bool {
		text := screen.Text()
		return semanticEditorReady(screen) && !strings.Contains(text, "Sessions ·") && strings.Contains(text, "resume searchable marker")
	})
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
	waitLanguageEditorReady(t, q)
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

func TestSessionCwdLookupFailureStopsStartup(t *testing.T) {
	home, work, stored := t.TempDir(), t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"language":"zh"}`)
	store, err := session.New(session.OpenOptions{Cwd: stored, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(agentMessageUser("workspace fixture")); err != nil {
		t.Fatal(err)
	}
	// A symlink loop reliably makes Stat fail without reporting absence,
	// like an I/O error on a temporarily unavailable network mount.
	if err := os.Remove(stored); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(stored, stored); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"text", "rpc"} {
		t.Run(mode, func(t *testing.T) {
			q := startReviewPTY(t, home, work, agentDir, "--mode", mode, "--session", store.File())
			q.wait("无法检查会话工作目录")
			q.finishExitCode(1)
		})
	}
}

func TestMissingSessionCwdDisplaysPathsAsSingleLines(t *testing.T) {
	var output strings.Builder
	console, in, lifecycle, cleanup := testPickerConsoleWithOutput(t, &output)
	t.Cleanup(cleanup)
	console.SetPresentation(terminal.PresentationSnapshot{Language: config.LanguageChinese})
	if _, err := io.WriteString(in, "\r"); err != nil {
		t.Fatal(err)
	}
	confirmed, err := confirmMissingSessionCwd(console, lifecycle, "项目\n目录", "工作\t目录")
	if err != nil || confirmed {
		t.Fatalf("default directory fallback: confirmed=%v, err=%v", confirmed, err)
	}
	for _, path := range []string{`"项目\n目录"`, `"工作\t目录"`} {
		if !strings.Contains(output.String(), path) {
			t.Errorf("picker did not display %s as a single path: %q", path, output.String())
		}
	}
}

func TestMissingSessionCwdRequiresVisibleAction(t *testing.T) {
	// Seven rows leave room for the title and one choice, not the question.
	// The Chinese action needs 20 cells plus the markers and right margin.
	for _, width := range []int{24, 25} {
		t.Run(fmt.Sprintf("width %d", width), func(t *testing.T) {
			console, in, lifecycle, cleanup := testPickerConsole(t)
			t.Cleanup(cleanup)
			console.SetPresentation(terminal.PresentationSnapshot{Language: config.LanguageChinese})
			console.SizeFunc = func() (int, int) { return width, 7 }
			if _, err := io.WriteString(in, "\x1b[A\r\x03"); err != nil {
				t.Fatal(err)
			}
			confirmed, err := confirmMissingSessionCwd(console, lifecycle, "missing", "current")
			if err != nil || confirmed != (width == 25) {
				t.Fatalf("directory fallback: confirmed=%v, err=%v", confirmed, err)
			}
		})
	}
}

func writePickerSessionHeader(t *testing.T, path string, header session.SessionHeader) {
	t.Helper()
	data, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	writeAppFile(t, path, string(data)+"\n")
}

func TestMissingSessionCwdRejectsChangedSession(t *testing.T) {
	// Change just one field after the prompt. A different ID must not
	// mask a missing check for a changed directory or redirected link.
	for _, change := range []string{"id", "cwd", "symlink target", "in-memory symlink target"} {
		t.Run(change, func(t *testing.T) {
			home, work := t.TempDir(), t.TempDir()
			agentDir := filepath.Join(home, "agent")
			reviewSettings(t, agentDir, "http://127.0.0.1:1")
			header := session.SessionHeader{
				Type: "session", Version: new(session.CurrentSessionVersion), ID: "original",
				Timestamp: "2026-01-01T00:00:00Z", Cwd: filepath.Join(home, "missing"),
			}
			path := filepath.Join(home, "session.jsonl")
			writePickerSessionHeader(t, path, header)
			args := []string{"--session", path, "--deny-project"}
			if change == "in-memory symlink target" {
				args = append(args, "--no-session")
			}
			q := startReviewPTY(t, home, work, agentDir, args...)
			q.wait("Continue in current directory")
			switch change {
			case "id":
				header.ID = "replacement"
				writePickerSessionHeader(t, path, header)
			case "cwd":
				header.Cwd = work
				writePickerSessionHeader(t, path, header)
			case "symlink target", "in-memory symlink target":
				// Keep the exact same file and header at a new canonical path.
				target := filepath.Join(home, "moved.jsonl")
				if err := os.Rename(path, target); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			q.write("\x1b[A\r")
			q.wait("Session changed during directory confirmation")
			q.finishExitCode(1)
		})
	}
}

func TestRPCMissingSessionCwdUsesBootstrapLanguage(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"language":"zh"}`)
	writeAppFile(t, filepath.Join(work, ".pi", "settings.json"), `{"language":"en"}`)
	path := filepath.Join(home, "session.jsonl")
	writePickerSessionHeader(t, path, session.SessionHeader{
		Type: "session", Version: new(session.CurrentSessionVersion), ID: "missing",
		Timestamp: "2026-01-01T00:00:00Z", Cwd: filepath.Join(home, "项目\n目录"),
	})
	// The RPC error has one line per path. A newline in the stored
	// directory must not split it into extra diagnostic lines.
	q := startReviewPTY(t, home, work, agentDir, "--mode", "rpc", "--session", path, "--approve")
	q.wait("已存会话的工作目录不存在：")
	q.wait(`项目\n目录"`)
	q.wait("会话文件：")
	q.wait("当前工作目录：")
	q.finishExitCode(1)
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
	q.wait("Continue in current directory")
	q.wait("Enter confirm")
	q.write("\x1b[A\r") // No is the default.
	waitLanguageEditorReady(t, q)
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
	waitLanguageEditorReady(t, q)
	q.write("/resume\r")
	q.waitScreen("Sessions · 2 matches")
	q.write("not-a-session")
	queryReady := func(screen *testutil.VTModel) bool {
		text := screen.Text()
		return semanticEditorReady(screen) && strings.Contains(text, "Sessions · 0 matches") && strings.Contains(text, "not-a-session")
	}
	waitScreenState(q, "complete query before suspension", queryReady)
	q.write("\x1a")
	resumeStoppedPicker(t, q)
	// Require fresh output after SIGCONT before inspecting the VT model.
	q.wait("Sessions · 0 matches")
	waitScreenState(q, "restored query and focus", queryReady)
	q.write("\x1b")
	waitScreenState(q, "restored editor draft", func(screen *testutil.VTModel) bool {
		text := screen.Text()
		return semanticEditorReady(screen) && strings.Contains(text, "/resume") && !strings.Contains(text, "not-a-session")
	})
	q.write("\x15/quit\r")
	q.finish()
}

func resumeStoppedPicker(t *testing.T, q *reviewPTY) {
	t.Helper()
	q.wait("\x1b[?2004l")
	// Wait for the kernel stop event, not just the terminal cleanup bytes.
	watchdog := time.AfterFunc(8*time.Second, func() { _ = q.cmd.Process.Kill() })
	defer watchdog.Stop()
	if _, err := syscall.Wait4(q.cmd.Process.Pid, nil, syscall.WUNTRACED, nil); err != nil {
		t.Fatal(err)
	}
	state, err := term.GetState(int(q.tty.Fd()))
	if err != nil || !sameTermState(state, q.original) {
		t.Fatalf("picker suspension did not restore terminal: %v", err)
	}
	if err := q.cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	q.wait("\x1b[?2004h")
}

func TestTrustPickerResumeReturnsInputToEditor(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-session")
	waitLanguageEditorReady(t, q)
	q.write("/trust\r")
	q.wait("Project trust")
	if err := q.cmd.Process.Signal(syscall.SIGTSTP); err != nil {
		t.Fatal(err)
	}
	resumeStoppedPicker(t, q)
	q.wait("Project trust")
	q.write("\x03")
	waitLanguageEditorReady(t, q)
	q.write("after-resume")
	q.waitScreen("after-resume")
	q.write("\x15/quit\r")
	q.finish()
}

func TestShutdownDuringPickerRestoresTerminal(t *testing.T) {
	for _, tc := range []struct{ command, title string }{
		{"model", "Models ·"},
		{"trust", "Project trust"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			home, work := t.TempDir(), t.TempDir()
			agentDir := filepath.Join(home, "agent")
			reviewSettings(t, agentDir, "http://127.0.0.1:1")
			q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-session")
			waitLanguageEditorReady(t, q)
			q.write("/" + tc.command + "\r")
			q.wait(tc.title)
			if err := q.cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			q.finish()
			if tc.command != "trust" {
				return
			}
			if _, err := os.Stat(filepath.Join(agentDir, "trust.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected trust store after shutdown: %v", err)
			}
		})
	}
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

func TestResumeRejectsChangedSelection(t *testing.T) {
	for _, entry := range []string{"--resume", "/resume"} {
		t.Run(entry, func(t *testing.T) {
			home, work := t.TempDir(), t.TempDir()
			agentDir := filepath.Join(home, "agent")
			reviewSettings(t, agentDir, "http://127.0.0.1:1")
			dir := filepath.Join(home, "sessions")
			candidate := shellSessionStore(t, work, agentDir, dir)
			header := *candidate.Header()
			candidate.Unlock()
			args := []string{"--session-dir", dir, "--deny-project", "--language", "zh"}
			if entry == "--resume" {
				args = append(args, entry)
			}
			q := startReviewPTY(t, home, work, agentDir, args...)
			if entry == "/resume" {
				waitLanguageEditorReady(t, q)
				q.write("/resume\r")
			}
			q.waitScreen("›   seed")
			// Only change one field, after the candidate is visible.
			if entry == "--resume" {
				header.ID = "replacement"
			} else {
				header.Cwd = home
			}
			writePickerSessionHeader(t, candidate.File(), header)
			q.write("\r")
			q.wait("所选会话已更改")
			if entry == "--resume" {
				q.finishExitCode(1)
				return
			}
			waitLanguageEditorReady(t, q)
			q.write("\x15/quit\r")
			q.finish()
		})
	}
}

// A4-11: the session picker selects A → B → A across workspace sessions,
// stays bounded, and restores the submitted draft when it is cancelled.
func TestActualSessionPickerSelectsAndCancelsInWorkspace(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	dir := filepath.Join(home, "sessions")
	var active string
	for i, prompt := range []string{"alpha synthetic prompt", "beta synthetic prompt"} {
		store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: dir, AgentDir: agentDir, Persist: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: prompt}}); err != nil {
			t.Fatal(err)
		}
		// The picker sorts newest first. Do not depend on filesystem clock resolution.
		modified := time.Date(2026, 1, 2-i, 0, 0, 0, 0, time.UTC)
		if err := os.Chtimes(store.File(), modified, modified); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			active = store.File()
		}
	}
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--session", active)
	waitLanguageEditorReady(t, q)
	q.write("/resume\r")
	q.waitScreen("› ✓ alpha synthetic prompt")
	q.write("\x1b[B")
	q.waitScreen("›   beta synthetic prompt")
	q.write("\x1b[A")
	q.waitScreen("› ✓ alpha synthetic prompt")
	q.write("\x03")
	waitScreenState(q, "cancelled picker restores draft", func(screen *testutil.VTModel) bool {
		text := screen.Text()
		return semanticEditorReady(screen) && !strings.Contains(text, "Sessions ·") && strings.Contains(text, "/resume")
	})
	q.write("\x03")
	q.waitScreenGone("/resume")
	q.write("/quit\r")
	q.finish()
}

func testPickerConsole(t *testing.T) (*terminal.Console, *os.File, *terminalLifecycle, func()) {
	t.Helper()
	return testPickerConsoleWithOutput(t, io.Discard)
}

func testPickerConsoleWithOutput(t *testing.T, out io.Writer) (*terminal.Console, *os.File, *terminalLifecycle, func()) {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	console := terminal.NewConsole(inR, out)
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

type pickerOutput struct {
	err      error
	shutdown chan<- os.Signal
}

func (w *pickerOutput) Write(p []byte) (int, error) {
	if w.shutdown != nil {
		w.shutdown <- syscall.SIGTERM
		w.shutdown = nil
	}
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
		_, _, err := runChoicePickerLive(console, lifecycle, picker, tick, func() bool {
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

func TestStartupPickerRequiresCurrentFrame(t *testing.T) {
	type result struct {
		cancelled bool
		err       error
	}
	choice := func(console *terminal.Console, lifecycle *terminalLifecycle) result {
		picker := &terminal.ChoicePicker{RequireFullLabel: true, Options: []terminal.ChoiceOption{{Label: "信任"}}}
		index, cancelled, err := runChoicePicker(console, lifecycle, picker)
		return result{cancelled && index == -1, err}
	}
	retryPicker, actions := (&runtime{}).mcpActionPicker(mcp.ServerDetail{
		Status:   mcp.ServerStatus{Name: "target", State: "failed", ConfigEnabled: true},
		CanRetry: true,
	})
	retryPicker.Selected = slices.Index(actions, "retry")
	if retryPicker.Selected < 0 {
		t.Fatal("failed server has no retry action")
	}
	retry := func(console *terminal.Console, lifecycle *terminalLifecycle) result {
		index, cancelled, err := runChoicePicker(console, lifecycle, retryPicker)
		return result{cancelled && index == -1, err}
	}
	resume := func(console *terminal.Console, lifecycle *terminalLifecycle) result {
		selector := NewSelector([]session.SessionInfo{{ID: "first"}, {ID: "second"}}, "")
		selected, cancelled, err := runSessionPicker(console, lifecycle, selector)
		return result{cancelled && selected == nil, err}
	}
	for _, tc := range []struct {
		name         string
		run          func(*terminal.Console, *terminalLifecycle) result
		initialWidth int
		keys         []string
		wantErr      error
	}{
		// At the original width the first write after Enter restores the editor.
		{"shutdown during choice dismissal", choice, 80, []string{"\r"}, errTerminalShutdown},
		{"shutdown during session dismissal", resume, 80, []string{"\r"}, errTerminalShutdown},
		{"choice dismissal fails", choice, 80, []string{"\r"}, io.ErrClosedPipe},
		{"session dismissal fails", resume, 80, []string{"\r"}, io.ErrClosedPipe},
		{"choice resize fails", choice, 60, nil, io.ErrClosedPipe},
		{"session resize fails", resume, 60, nil, io.ErrClosedPipe},
		{"confirm redraw fails", choice, 60, []string{"\r"}, io.ErrClosedPipe},
		{"navigation redraw fails before confirm", resume, 60, []string{"\x1b[B", "\r"}, io.ErrClosedPipe},
		// Enter before the resize redraw must not rerun a failed server's setup.
		{"MCP retry hidden before resize", retry, 5, []string{"\r", "\x03"}, nil},
		// Both sizes fit. Enter must redraw, not confirm, and Ctrl+C must still cancel.
		{"choice stale frame", choice, 60, []string{"\r", "\x03"}, nil},
		{"session stale frame", resume, 60, []string{"\r", "\x03"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &pickerOutput{}
			console, _, _, cleanup := testPickerConsoleWithOutput(t, out)
			defer cleanup()
			// Use synthetic input in the fake-clock bubble, with no pipe reads.
			console.Pause()
			synctest.Test(t, func(t *testing.T) {
				inputs := make(chan terminal.Input, max(1, len(tc.keys)))
				defer close(inputs)
				console.Inputs = inputs
				width := tc.initialWidth
				console.SizeFunc = func() (int, int) { return width, 24 }
				lifecycle := &terminalLifecycle{console: console, signals: make(chan os.Signal, 1)}
				finished := make(chan result, 1)
				go func() { finished <- tc.run(console, lifecycle) }()
				synctest.Wait() // Initial draw succeeded and the picker is waiting for input.

				width = 80
				if tc.wantErr == errTerminalShutdown {
					out.shutdown = lifecycle.signals
				} else {
					out.err = tc.wantErr
				}
				if tc.keys == nil {
					inputs <- terminal.Input{Resize: true}
				} else {
					// A key can force a redraw before the resize event arrives.
					for _, key := range tc.keys {
						inputs <- terminal.Input{Key: []byte(key)}
					}
				}
				select {
				case got := <-finished:
					if !got.cancelled || !errors.Is(got.err, tc.wantErr) {
						t.Fatalf("picker returned %+v; want cancellation with error %v", got, tc.wantErr)
					}
				case <-time.After(time.Second):
					t.Fatal("picker still waiting after cancellation or redraw failure")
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

	for _, tc := range []struct {
		width, height int
		visible       bool
	}{
		{80, 5, false}, // No list row below the search field.
		{6, 6, false},  // One cell remains after the markers, but 中 needs two.
		{7, 6, true},
	} {
		t.Run(fmt.Sprintf("Chinese title at %dx%d", tc.width, tc.height), func(t *testing.T) {
			console, in, lifecycle, cleanup := testPickerConsole(t)
			defer cleanup()
			console.SizeFunc = func() (int, int) { return tc.width, tc.height }
			selector := NewSelector([]session.SessionInfo{{ID: "first", Name: "中文"}}, "")
			selector.Chinese = true
			// Ctrl+C must cancel if Enter could not open the hidden session.
			if _, err := io.WriteString(in, "\r\x03"); err != nil {
				t.Fatal(err)
			}
			selected, cancelled, err := runSessionPicker(console, lifecycle, selector)
			if err != nil || cancelled == tc.visible || (selected != nil) != tc.visible {
				t.Fatalf("visible=%v: selected=%v cancelled=%v err=%v", tc.visible, selected, cancelled, err)
			}
		})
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

		idx, cancelled, err := runChoicePicker(console, lifecycle, makeChoicePicker(3, 0))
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
