//go:build unix

package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/session"
)

// The startup banner shows psi's half-block Ψ mark with the version on its
// baseline and the key hints on the very next row, unless quietStartup is
// set. Like Pi's header, it is UI chrome: it never enters the session file.
func TestActualAppStartupBanner(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","compaction":{"enabled":false},"outputPad":0}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"anthropic":{"baseUrl":"http://127.0.0.1:9/v1","models":[{"id":"m","maxTokens":4096,"contextWindow":8192}]}}}`)
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"synthetic-key"}}`)
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(agentMessageUser("seed")); err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--session", store.File())
	q.prompt()
	screen := q.screen.Text()
	// The child process gets a constructed environment without TERM_PROGRAM,
	// so the logo branch always renders here; the wordmark branch is pinned
	// by unit tests.
	if n := strings.Count(screen, "▀█▀") + strings.Count(screen, "█ ▄ █"); n < 2 {
		t.Fatalf("startup banner missing the Psi mark: %q", screen)
	}
	if !strings.Contains(screen, " v") && !strings.Contains(screen, "psi v") {
		t.Fatalf("startup banner missing the version: %q", screen)
	}
	// The mark and the hints are adjacent rows: no blank line may split them.
	rows := strings.Split(screen, "\n")
	markRow := -1
	for i, row := range rows {
		if strings.Contains(row, "█ ▄ █") {
			markRow = i
			break
		}
	}
	if markRow < 0 {
		t.Fatalf("startup banner missing the mark row: %q", screen)
	}
	// Like Pi's `${bottom} ${hints}`, the hints share the logo's bottom row:
	// mark top, then mark bottom with hints, with no blank row between.
	if markRow+1 >= len(rows) || !strings.Contains(rows[markRow], "█ ▄ █") || !strings.Contains(rows[markRow+1], "▀█▀") || !strings.Contains(rows[markRow+1], "esc interrupt") {
		t.Fatalf("mark halves and hints must be adjacent rows: %q", screen)
	}
	q.write("/quit\r")
	q.finish()

	quiet := filepath.Join(home, "agent-quiet")
	writeAppFile(t, filepath.Join(quiet, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","quietStartup":true,"compaction":{"enabled":false},"outputPad":0}`)
	writeAppFile(t, filepath.Join(quiet, "models.json"), `{"providers":{"anthropic":{"baseUrl":"http://127.0.0.1:9/v1","models":[{"id":"m","maxTokens":4096,"contextWindow":8192}]}}}`)
	writeAppFile(t, filepath.Join(quiet, "auth.json"), `{"anthropic":{"type":"api_key","key":"synthetic-key"}}`)
	q2 := startReviewPTY(t, home, work, quiet, "--deny-project", "--session", store.File())
	q2.prompt()
	if screen2 := q2.screen.Text(); strings.Contains(screen2, "▀█▀") || strings.Contains(screen2, "█ ▄ █") || strings.Contains(screen2, "psi v") {
		t.Fatalf("quietStartup still printed the banner: %q", screen2)
	}
	q2.write("/quit\r")
	q2.finish()

	raw, err := os.ReadFile(store.File())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "▀█▀") {
		t.Fatal("startup banner leaked into the session file")
	}
}
