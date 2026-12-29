//go:build unix

package app

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/creack/pty"

	"github.com/hypernewbie/psi/internal/session"
)

// TestContextPanelBinary proves /context against the built binary on a seeded
// offline session. The fixture stays isolated: temp HOME, agent, sessions, and
// workspace; no credentials, personal profile, provider, or MCP server.
func TestContextPanelBinary(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("set -psi-test-binary to run the binary context panel proof")
	}
	home, work, agentDir, sessions := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: sessions, AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	rules := "abcdef"
	if _, err := store.AppendMessage(session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "",
		Sections:   map[string]*string{"rules": &rules},
		ToolsAdded: []session.Tool{{Name: "read", Description: "", Parameters: json.RawMessage(`{}`)}},
	}}); err != nil {
		t.Fatal(err)
	}
	userID, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "abcd"}})
	if err != nil {
		t.Fatal(err)
	}

	q := startReviewPTY(t, home, work, agentDir,
		"--deny-project", "--no-mcp", "--no-skills", "--no-context-files", "--session", store.File())
	waitLanguageEditorReady(t, q)
	// The default review PTY is tall enough to show the entire root.
	// Use a shorter viewport so the root exceeds one page and exercises paging.
	if err := pty.Setsize(q.master, &pty.Winsize{Rows: 20, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	q.screen.Resize(80, 20)
	q.write("/context\r")
	promptRow := regexp.MustCompile(`System prompt\s+2(\s|$)`)
	toolRow := regexp.MustCompile(`Tool definitions\s+16(\s|$)`)
	userRow := regexp.MustCompile(`User messages\s+11(\s|$)`)
	q.waitScreenMatch("context panel", func(screen string) bool {
		return strings.Contains(screen, "Context · ") &&
			strings.Contains(screen, "Basis: estimated") &&
			strings.Contains(screen, "Composition total 29") &&
			strings.Contains(screen, "Headline 29") &&
			!strings.Contains(screen, "Accounting details") &&
			promptRow.MatchString(screen) && toolRow.MatchString(screen) && userRow.MatchString(screen)
	})
	q.write("\x1b[B")
	q.waitScreenMatch("tool definitions selected", func(screen string) bool {
		return strings.Contains(screen, "→ Tool definitions")
	})
	q.write("\r")
	groupScreen := func(screen string) bool {
		return strings.Contains(screen, "Context › Tool definitions") &&
			!strings.Contains(screen, "Context › Tool definitions ›") &&
			strings.Contains(screen, "built-in / other") && strings.Contains(screen, "MCP")
	}
	q.waitScreenMatch("tool definition groups", groupScreen)
	q.write("\r")
	q.waitScreenMatch("built-in tools", func(screen string) bool {
		return strings.Contains(screen, "Context › Tool definitions › built-in / other") &&
			strings.Contains(screen, "read  16 tokens")
	})
	q.write("\x1b[D")
	q.waitScreenMatch("back to definition groups", groupScreen)
	q.write("\x1b[D")
	rootScreen := func(screen string) bool {
		return strings.Contains(screen, "Context · ") &&
			strings.Contains(screen, "Headline 29") &&
			!strings.Contains(screen, "Context ›")
	}
	q.waitScreenMatch("back to root", rootScreen)
	q.write("\x1b[B")
	q.waitScreenMatch("user messages selected", func(screen string) bool {
		return strings.Contains(screen, "→ User messages")
	})
	q.write("\r")
	q.waitScreenMatch("saved user entry", func(screen string) bool {
		return strings.Contains(screen, "Context › User messages") &&
			strings.Contains(screen, userID) &&
			strings.Contains(screen, "user  11 tokens")
	})
	q.write("\x1b[D")
	q.waitScreenMatch("back to root from user messages", rootScreen)
	q.write("\x1b[6~")
	q.waitScreenMatch("last context page", func(screen string) bool {
		return strings.Contains(screen, "Accounting details") && !strings.Contains(screen, "Headline 29")
	})
	q.write("\x1b[B")
	q.waitScreen("→ Hidden / not sent  0 entries")
	q.write("\x1b[B")
	q.waitScreen("→ Accounting details")
	// Paging again at the end leaves this choice visible without following it.
	q.write("\x1b[6~\r")
	q.waitScreen("Context › Accounting")
	if err := pty.Setsize(q.master, &pty.Winsize{Rows: 10, Cols: 28}); err != nil {
		t.Fatal(err)
	}
	q.screen.Resize(28, 10)
	q.waitScreenMatch("accounting at narrow width", func(screen string) bool {
		return strings.Contains(screen, "Context › Accounting") && strings.Contains(screen, "\nusable provider usage)")
	})
	q.write("\x1b[D")
	q.waitScreen("→ Accounting details")
	if err := pty.Setsize(q.master, &pty.Winsize{Rows: 20, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	q.screen.Resize(80, 20)
	q.waitScreenMatch("accounting selection after widening", func(screen string) bool {
		return strings.Contains(screen, "→ Accounting details") && strings.Contains(screen, "Hidden / not sent  0 entries")
	})
	q.write("\x1b[5~")
	q.waitScreenMatch("first context page", func(screen string) bool {
		return rootScreen(screen) && strings.Contains(screen, "Composition total 29")
	})
	q.write("\x1b")
	q.waitScreenMatch("panel closed", func(screen string) bool {
		return !strings.Contains(screen, "Composition total") && !strings.Contains(screen, "Context ›")
	})

	// At this height a choice panel has one row in its application budget.
	// That row must show content and let both paging and opening work.
	if err := pty.Setsize(q.master, &pty.Winsize{Rows: 6, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	q.screen.Resize(80, 6)
	q.write("/context\r")
	q.waitScreen("Headline 29")
	q.write("\x1b[6~")
	q.waitScreen("Native auto-compaction:")
	q.write("\x1b[B")
	q.waitScreen("→ System prompt")
	q.write("\r")
	q.waitScreen("→ rules  2 tokens")
	q.write("\x1b[D")
	q.waitScreen("→ System prompt")
	q.write("\x1b")
	q.waitScreenMatch("one-row panel closed", func(screen string) bool {
		return !strings.Contains(screen, "→ System prompt")
	})
	if err := pty.Setsize(q.master, &pty.Winsize{Rows: 24, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	q.screen.Resize(80, 24)
	q.write("/hotkeys\r")
	q.waitScreen("Keys (fixed")
	q.write("/quit\r")
	q.finish()

	t.Run("Simplified Chinese", func(t *testing.T) {
		q := startReviewPTY(t, home, work, agentDir,
			"--deny-project", "--no-mcp", "--no-skills", "--no-context-files", "--language", "zh", "--session", store.File())
		waitLanguageEditorReady(t, q)
		before, err := os.ReadFile(store.File())
		if err != nil {
			t.Fatal(err)
		}
		q.write("/context\r")
		root := regexp.MustCompile(`构\s*成\s*合\s*计\s+29`)
		waitLanguageScreenMatch(t, q, root)
		q.write("\x1b[B")
		waitLanguageScreenMatch(t, q, regexp.MustCompile(`→ 工\s*具\s*定\s*义\s+16`))
		q.write("\r")
		waitLanguageScreenMatch(t, q, regexp.MustCompile(`上\s*下\s*文\s+› 工\s*具\s*定\s*义`))
		q.write("\r")
		waitLanguageScreenMatch(t, q, regexp.MustCompile(`read\s+16 个\s*令\s*牌`))
		q.write("\x1b[D\x1b[D")
		waitLanguageScreenMatch(t, q, root)
		q.write("\x1b[B\r")
		waitLanguageScreenMatch(t, q, regexp.MustCompile(regexp.QuoteMeta(userID)+`\s+user\s+11 个\s*令\s*牌`))
		q.write("\x1b")
		q.waitScreenMatch("context closed", func(screen string) bool {
			return semanticEditorReady(q.screen) && !strings.Contains(screen, userID)
		})
		after, err := os.ReadFile(store.File())
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("context navigation changed the session file: %v", err)
		}
		q.write("/quit\r")
		q.finish()
	})
}

func TestContextPanelBinaryMissingSchema(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("set -psi-test-binary to run the binary context panel proof")
	}
	home, work, agentDir, sessions := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: sessions, AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	// The recorded base has a writer but floors to zero tokens.
	writerID, err := store.AppendMessage(session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "ab",
		ToolsAdded: []session.Tool{
			{Name: "read"},
			{Name: "mcp__docs_archive__lookup", Parameters: json.RawMessage(`{}`)},
			{Name: "mcp__legacy__lookup", Parameters: json.RawMessage(`{}`)},
		},
		MCPToolServers: map[string]string{"mcp__docs_archive__lookup": "docs-archive"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "abcd"}}); err != nil {
		t.Fatal(err)
	}

	q := startReviewPTY(t, home, work, agentDir,
		"--deny-project", "--no-mcp", "--no-skills", "--no-context-files", "--session", store.File())
	q.prompt()
	q.write("/context\r")
	q.waitScreenMatch("zero-token prompt and missing schema costs", func(screen string) bool {
		text := strings.Join(strings.Fields(screen), " ")
		return strings.Contains(text, "estimate incomplete") && strings.Contains(text, "Headline 11") &&
			strings.Contains(text, "→ System prompt 0 0.0%") &&
			strings.Contains(text, "Tool definitions 0 0.0%")
	})
	q.write("\r")
	q.waitScreen("→ base  0 tokens")
	q.write("\r")
	q.waitScreen("Writer entry: " + writerID)
	q.write("\x1b[D")
	q.waitScreenMatch("back to zero-token prompt parts", func(screen string) bool {
		return strings.Contains(screen, "Context › System prompt") && strings.Contains(screen, "→ base  0 tokens") &&
			!strings.Contains(screen, "Writer entry:")
	})
	q.write("\x1b[D")
	q.waitScreenMatch("back to zero-token categories", func(screen string) bool {
		return strings.Contains(screen, "→ System prompt") && strings.Contains(screen, "Composition total 11")
	})
	q.write("\x1b[B")
	q.waitScreenMatch("incomplete tool category selected", func(screen string) bool {
		return strings.Contains(screen, "→ Tool definitions") && strings.Contains(screen, "0.0%")
	})
	q.write("\r")
	q.waitScreenMatch("incomplete tool groups", func(screen string) bool {
		return strings.Contains(screen, "Context › Tool definitions") &&
			strings.Contains(screen, "built-in / other  0 tokens") &&
			strings.Contains(screen, "MCP  0 tokens") &&
			strings.Contains(screen, "Tool cost omitted: estimate incomplete.")
	})
	q.write("\r")
	q.waitScreenMatch("incomplete recorded tool row", func(screen string) bool {
		return strings.Contains(screen, "Context › Tool definitions › built-in / other") &&
			strings.Contains(screen, "read  0 tokens")
	})
	q.write("\x1b[D")
	q.waitScreenMatch("back to incomplete tool groups", func(screen string) bool {
		return strings.Contains(screen, "Context › Tool definitions") &&
			!strings.Contains(screen, "Context › Tool definitions ›")
	})
	q.write("\x1b[B")
	q.waitScreen("→ MCP  0 tokens")
	q.write("\r")
	q.waitScreenMatch("saved MCP server groups without a running catalog", func(screen string) bool {
		return strings.Contains(screen, "→ Server: docs-archive  0 tokens · tools: 1") &&
			strings.Contains(screen, "Server not recorded  0 tokens · tools: 1")
	})
	q.write("\r")
	q.waitScreen("→ mcp__docs_archive__lookup  0 tokens")
	q.write("\r")
	q.waitScreenMatch("persisted MCP tool declaration detail", func(screen string) bool {
		return strings.Contains(screen, "Tool: mcp__docs_archive__lookup") &&
			strings.Contains(screen, "Declaration entry: "+writerID)
	})
	q.write("\x1b[D\x1b[D\x1b[D\x1b[D")
	q.waitScreenMatch("back to incomplete root", func(screen string) bool {
		return strings.Contains(screen, "Context · ") && strings.Contains(screen, "estimate incomplete") &&
			!strings.Contains(screen, "Context ›")
	})
	if err := pty.Setsize(q.master, &pty.Winsize{Rows: 40, Cols: 40}); err != nil {
		t.Fatal(err)
	}
	q.screen.Resize(40, 40)
	q.waitScreenMatch("narrow context warning", func(screen string) bool {
		return strings.Contains(screen, "Tool basis: recorded declarations") && strings.Contains(screen, "estimate incomplete")
	})
	if err := pty.Setsize(q.master, &pty.Winsize{Rows: 40, Cols: 28}); err != nil {
		t.Fatal(err)
	}
	q.screen.Resize(28, 40)
	q.waitScreen("11 tokens · 100.0%")
	q.write("\x1b")
	q.waitScreenMatch("panel closed", func(screen string) bool {
		return !strings.Contains(screen, "11 tokens · 100.0%") && !strings.Contains(screen, "estimate incomplete")
	})
	q.write("/quit\r")
	q.finish()
}

// TestContextPanelBinaryAudit proves the offline audit screens against the
// built binary: edited and hidden entries expose IDs and outcomes only in
// detail rows, while original, replacement, and excluded payloads never reach
// the terminal.
func TestContextPanelBinaryAudit(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("set -psi-test-binary to run the binary context panel proof")
	}
	home, work, agentDir, sessions := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: sessions, AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "abcdef",
		ToolsAdded: []session.Tool{{Name: "read"}},
	}}); err != nil {
		t.Fatal(err)
	}
	const originalBody = "CANARY_AUDIT_ORIGINAL"
	const replacedBody = "CANARY_AUDIT_REPLACEMENT"
	const omittedBody = "CANARY_AUDIT_OMITTED"
	const shellCommand = "echo CANARY_AUDIT_SHELL_COMMAND"
	const shellOutput = "CANARY_AUDIT_SHELL_OUTPUT"
	targetID, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: originalBody}})
	if err != nil {
		t.Fatal(err)
	}
	helloID, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "hello"}})
	if err != nil {
		t.Fatal(err)
	}
	omittedID, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: omittedBody}})
	if err != nil {
		t.Fatal(err)
	}
	excluded := true
	shellID, err := store.AppendMessage(session.AgentMessage{Role: "bashExecution", BashExecution: &session.BashExecutionMessage{
		Role: "bashExecution", Command: shellCommand, Output: shellOutput, ExcludeFromContext: &excluded, Timestamp: 1,
	}})
	if err != nil {
		t.Fatal(err)
	}
	editReplace, err := store.AppendContextEdit(targetID, json.RawMessage(`{"content":"`+replacedBody+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	editOmit, err := store.AppendContextEdit(omittedID, nil)
	if err != nil {
		t.Fatal(err)
	}

	q := startReviewPTY(t, home, work, agentDir,
		"--deny-project", "--no-mcp", "--no-skills", "--no-context-files", "--session", store.File())
	q.prompt()
	// Keep the full audit root visible; the other binary proof exercises paging.
	if err := pty.Setsize(q.master, &pty.Winsize{Rows: 28, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	q.screen.Resize(80, 28)
	q.write("/context\r")
	noPayload := func(screen string) bool {
		for _, canary := range []string{originalBody, replacedBody, omittedBody, shellCommand, shellOutput} {
			if strings.Contains(screen, canary) {
				return false
			}
		}
		return true
	}
	rootScreen := func(screen string) bool {
		return strings.Contains(screen, "Composition total 29 (estimated)") &&
			strings.Contains(screen, "Tool basis: recorded declarations · estimate incomplete") &&
			strings.Contains(screen, "Edits: 1 omitted · 1 replaced · 2 records on 2 targets") &&
			strings.Contains(screen, "omitted 15 tokens · replaced 15 → 16 tokens") &&
			strings.Contains(screen, "Hidden / not sent  4 entries") &&
			strings.Contains(screen, "inactive 0 · compacted 0 · omitted by edit 1") &&
			strings.Contains(screen, "excluded !! 1 · dropped assistant 0 · state/other 2") &&
			!strings.Contains(screen, "Context ›") &&
			!strings.Contains(screen, targetID) && !strings.Contains(screen, omittedID) && !strings.Contains(screen, shellID) &&
			!strings.Contains(screen, editReplace) && !strings.Contains(screen, editOmit) &&
			noPayload(screen)
	}
	q.waitScreenMatch("context audit root", rootScreen)

	q.write("\x1b[B")
	q.waitScreen("→ Tool definitions")
	q.write("\x1b[B")
	q.waitScreenMatch("user messages selected", func(screen string) bool {
		return strings.Contains(screen, "→ User messages") && rootScreen(screen)
	})
	q.write("\r")
	q.waitScreenMatch("audit user entries", func(screen string) bool {
		return strings.Contains(screen, "Context › User messages") &&
			strings.Contains(screen, targetID+"  user  16 tokens · edited") &&
			strings.Contains(screen, helloID+"  user  11 tokens") &&
			!strings.Contains(screen, omittedID) &&
			noPayload(screen)
	})
	q.write("\x1b[D")
	q.waitScreenMatch("audit root after users", rootScreen)

	q.write("\x1b[B")
	q.waitScreenMatch("edits selected", func(screen string) bool {
		return strings.Contains(screen, "→ Edits: 1 omitted · 1 replaced · 2 records on 2 targets") && rootScreen(screen)
	})
	q.write("\r")
	q.waitScreenMatch("audit edits screen", func(screen string) bool {
		return strings.Contains(screen, "Context › Edits") &&
			strings.Contains(screen, editReplace+" → target "+targetID+" · replaced · 15 → 16 tokens") &&
			strings.Contains(screen, editOmit+" → target "+omittedID+" · omitted · 15 → 0 tokens") &&
			noPayload(screen)
	})
	q.write("\x1b[D")
	q.waitScreenMatch("audit root after edits", rootScreen)

	q.write("\x1b[B")
	q.waitScreenMatch("hidden selected", func(screen string) bool {
		return strings.Contains(screen, "→ Hidden / not sent  4 entries") && rootScreen(screen)
	})
	q.write("\r")
	hiddenReasons := func(screen string) bool {
		return strings.Contains(screen, "Context › Hidden / not sent") &&
			strings.Contains(screen, "inactive  0 entries") &&
			strings.Contains(screen, "omitted by edit  1 entries") &&
			strings.Contains(screen, "excluded !!  1 entries") &&
			strings.Contains(screen, "state/other  2 entries") &&
			!strings.Contains(screen, targetID) && !strings.Contains(screen, omittedID) && !strings.Contains(screen, shellID) &&
			!strings.Contains(screen, editReplace) && !strings.Contains(screen, editOmit) &&
			noPayload(screen)
	}
	q.waitScreenMatch("audit hidden reasons", hiddenReasons)
	q.write("\x1b[B\x1b[B")
	q.waitScreenMatch("omitted reason selected", func(screen string) bool {
		return strings.Contains(screen, "→ omitted by edit") && hiddenReasons(screen)
	})
	q.write("\r")
	q.waitScreenMatch("audit omitted detail", func(screen string) bool {
		return strings.Contains(screen, "Context › Hidden / not sent › omitted by edit") &&
			strings.Contains(screen, omittedID+"  user") &&
			!strings.Contains(screen, shellID) &&
			noPayload(screen)
	})
	q.write("\x1b[D")
	q.waitScreenMatch("audit hidden reasons after omitted", func(screen string) bool {
		return strings.Contains(screen, "→ omitted by edit") && hiddenReasons(screen)
	})
	q.write("\x1b[B")
	q.waitScreenMatch("excluded shell selected", func(screen string) bool {
		return strings.Contains(screen, "→ excluded !!") && hiddenReasons(screen)
	})
	q.write("\r")
	q.waitScreenMatch("audit excluded shell detail", func(screen string) bool {
		return strings.Contains(screen, "Context › Hidden / not sent › excluded !!") &&
			strings.Contains(screen, shellID+"  shell command") &&
			!strings.Contains(screen, omittedID) &&
			noPayload(screen)
	})
	q.write("\x1b[D")
	q.waitScreenMatch("audit hidden reasons after shell", hiddenReasons)
	q.write("\x1b[D")
	q.waitScreenMatch("audit root after hidden", rootScreen)
	q.write("\x1b")
	q.waitScreenMatch("audit panel closed", func(screen string) bool {
		return !strings.Contains(screen, "Composition total") && !strings.Contains(screen, "Context ›") &&
			!strings.Contains(screen, "Hidden / not sent") && noPayload(screen)
	})
	q.write("/quit\r")
	q.finish()
}
