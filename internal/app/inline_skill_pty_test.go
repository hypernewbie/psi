//go:build unix

package app

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/hypernewbie/psi/internal/testutil"
)

func TestActualAppInlineSkill(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("set -psi-test-binary to run the actual-app inline skill check")
	}
	const prompt = "/skill:demo then (/skill:other), /skill:demo"
	home, work := t.TempDir(), t.TempDir()
	agentDir, sessionDir := filepath.Join(home, "agent"), filepath.Join(home, "sessions")
	skillDir := filepath.Join(agentDir, "skills", "demo")
	skillFile := filepath.Join(skillDir, "SKILL.md")
	otherDir := filepath.Join(agentDir, "skills", "other")
	otherFile := filepath.Join(otherDir, "SKILL.md")
	wantBlock := `<skill name="demo" location="` + skillFile + `">` + "\nReferences are relative to " + skillDir + ".\n\nDEMO_BODY /skill:third\n</skill>"
	wantOther := `<skill name="other" location="` + otherFile + `">` + "\nReferences are relative to " + otherDir + ".\n\nOTHER_BODY\n</skill>"
	var mu sync.Mutex
	var requests [][]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode provider request: %v", err)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		var text []string
		for _, message := range body.Messages {
			if message.Role != "user" {
				continue
			}
			for _, block := range message.Content {
				if block.Type == "text" {
					text = append(text, block.Text)
				}
			}
		}
		mu.Lock()
		requests = append(requests, text)
		mu.Unlock()
		writeAnthropicTestResponse(w, "inline-skill", "INLINE_SKILL_REPLY")
	}))
	t.Cleanup(server.Close)
	reviewSettings(t, agentDir, server.URL)
	writeAppFile(t, skillFile, "---\nname: demo\ndescription: Test skill\n---\nDEMO_BODY /skill:third\n")
	writeAppFile(t, otherFile, "---\nname: other\ndescription: Second skill\n---\nOTHER_BODY\n")
	writeAppFile(t, filepath.Join(agentDir, "skills", "third", "SKILL.md"), "---\nname: third\ndescription: Must not expand recursively\n---\nTHIRD_BODY\n")
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools", "--no-context-files", "--session-dir", sessionDir)
	waitScreenState(q, "ready editor", semanticEditorReady)
	q.write(prompt + "\r")
	waitScreenState(q, "collapsed skill group and idle editor", func(screen *testutil.VTModel) bool {
		text := screen.Text()
		at, demo, other := strings.Index(text, prompt), strings.Index(text, "[skill] demo"), strings.Index(text, "[skill] other")
		return at >= 0 && demo > at && other > demo &&
			!strings.Contains(text, "DEMO_BODY") && !strings.Contains(text, "OTHER_BODY") &&
			strings.Contains(text, "INLINE_SKILL_REPLY") && semanticEditorReady(screen)
	})
	q.write("\x0f")
	waitScreenState(q, "both skill bodies expanded", func(screen *testutil.VTModel) bool {
		text := screen.Text()
		return strings.Contains(text, "DEMO_BODY") && strings.Contains(text, "OTHER_BODY")
	})
	q.write("/quit\r")
	q.finish()
	mu.Lock()
	gotRequests := append([][]string(nil), requests...)
	mu.Unlock()
	if want := [][]string{{prompt, wantBlock, wantOther}}; !reflect.DeepEqual(gotRequests, want) {
		t.Fatalf("provider user blocks = %q, want %q", gotRequests, want)
	}

	files, err := filepath.Glob(filepath.Join(sessionDir, "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("session files = %q, err = %v", files, err)
	}
	file, err := os.Open(files[0])
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	users := 0
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		var entry struct {
			Message struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
				Skills  []string        `json:"psiSkills"`
			} `json:"message"`
		}
		if err := json.Unmarshal(lines.Bytes(), &entry); err != nil {
			t.Fatal(err)
		}
		if entry.Message.Role != "user" {
			continue
		}
		users++
		var text string
		if err := json.Unmarshal(entry.Message.Content, &text); err != nil || text != prompt || !reflect.DeepEqual(entry.Message.Skills, []string{wantBlock, wantOther}) {
			t.Fatalf("saved user = %q with skill snapshots %q, err = %v", text, entry.Message.Skills, err)
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if users != 1 {
		t.Fatalf("saved %d user records, want one", users)
	}
}

func TestPositionalSkillAnnotations(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	server, requests := newLanguageProvider(t)
	reviewSettings(t, agentDir, server.URL)
	writeAppFile(t, filepath.Join(agentDir, "skills", "demo", "SKILL.md"), "---\nname: demo\ndescription: Positional test skill\n---\nPOSITIONAL_BODY\n")
	const first = "first /skill:missing (/skill:demo)"
	const second = "second positional prompt"
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-context-files", "--no-tools", "--no-session", "--", first, second)
	q.wait(`Skill "missing" unavailable; skipped.`)
	q.wait("LANG_DONE_2")
	waitLanguageEditorReady(t, q)
	q.write("/quit\r")
	q.finish()
	if requests.count() != 2 {
		t.Fatalf("provider requests = %d, want two", requests.count())
	}
	for i := range 2 {
		body := string(requests.body(t, i))
		prompt, skill, next := strings.Index(body, first), strings.Index(body, "POSITIONAL_BODY"), strings.Index(body, second)
		if prompt < 0 || skill <= prompt || (i == 0 && next >= 0) || (i == 1 && next <= skill) || strings.Contains(body, "unavailable; skipped") {
			t.Fatalf("request %d misplaced the authored prompts or skill, or leaked a warning", i+1)
		}
	}
}
