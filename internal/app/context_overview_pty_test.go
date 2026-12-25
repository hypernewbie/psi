//go:build unix

package app

import (
	"strings"
	"testing"

	"github.com/creack/pty"
	"github.com/hypernewbie/psi/internal/session"
)

func TestContextOverviewBinary(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("set -psi-test-binary to run the binary context panel proof")
	}
	home, work, agentDir := t.TempDir(), t.TempDir(), t.TempDir()
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: t.TempDir(), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "abcdef", ToolsAdded: []session.Tool{{Name: "read"}},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "abcd"}}); err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agentDir,
		"--deny-project", "--no-mcp", "--no-skills", "--no-context-files", "--session", store.File())
	q.prompt()
	q.write("/context\r")
	q.waitScreenMatch("local context estimates", func(screen string) bool {
		return strings.Contains(screen, "Headline 13") && strings.Contains(screen, "Composition total 13") &&
			strings.Contains(screen, "Category       Tokens  Share") &&
			strings.Contains(screen, "estimate incomplete")
	})
	if err := pty.Setsize(q.master, &pty.Winsize{Rows: 6, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	q.screen.Resize(80, 6)
	q.waitScreenMatch("only the headline at one body row", func(screen string) bool {
		return strings.Contains(screen, "Headline 13") && !strings.Contains(screen, "Native auto-compaction:")
	})
	q.write("\x1b[6~")
	q.waitScreen("Native auto-compaction:")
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
	q.waitScreen("11 tokens · 84.6%")
	q.write("\x1b")
	q.waitScreenMatch("panel closed", func(screen string) bool {
		return !strings.Contains(screen, "11 tokens · 84.6%") && semanticEditorReady(q.screen)
	})
	q.write("/quit\r")
	q.finish()
}
