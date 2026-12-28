//go:build unix

package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestActualAppChineseEditorNotices(t *testing.T) {
	f := newQuitFixture(t)
	q := startReviewPTY(t, f.home, f.work, f.agentDir, "--deny-project", "--no-tools", "--language", "zh")
	waitLanguageEditorReady(t, q)
	q.write("\x0f")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`Shell\s*、\s*技\s*能\s*和\s*网\s*页\s*输\s*出\s*：\s*已\s*展\s*开`))
	q.write("quit\r")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`再\s*次\s*输\s*入\s+quit\s+或\s+exit\s+退\s*出`))
	q.write("exit\r")
	q.finish()
	if n := f.requests.Load(); n != 0 {
		t.Fatalf("provider requests = %d, want 0", n)
	}
}

func TestActualAppChineseStartupDiagnostics(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:9")
	writeAppFile(t, filepath.Join(agentDir, "web-search.json"), `{broken`)
	writeAppFile(t, filepath.Join(agentDir, "skills", "diagnostic-fixture", "SKILL.md"), "---\nname: diagnostic-fixture\n---\n")
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--language", "zh", "--use-theme", "missing-fixture")
	waitLanguageEditorReady(t, q)
	for _, want := range []string{
		`主\s*题\s*回\s*退\s*：\s*theme "missing-fixture"`,
		`提\s*示\s*：\s*web access: web-search\.json`,
		`提\s*示\s*：\s*技\s*能`,
	} {
		waitLanguageScreenMatch(t, q, regexp.MustCompile(want))
	}
	q.write("/quit\r")
	q.finish()
}

func TestActualAppChineseToolFailureAndOutputLimit(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	requests := &languageRequestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		turn := requests.add(body)
		w.Header().Set("Content-Type", "text/event-stream")
		if turn == 1 {
			fmt.Fprint(w, `event: message_start
data: {"message":{"id":"tool-response","model":"m","usage":{"input_tokens":1}}}

event: content_block_start
data: {"index":0,"content_block":{"type":"tool_use","id":"edit-fixture","name":"edit","input":{}}}

event: content_block_delta
data: {"index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"fixture.txt\",\"edits\":[{\"oldText\":\"not present\",\"newText\":\"replacement\"}]}"}}

event: content_block_stop
data: {"index":0}

event: message_delta
data: {"delta":{"stop_reason":"tool_use"}}

event: message_stop
data: {}

`)
			return
		}
		fmt.Fprint(w, `event: message_start
data: {"message":{"id":"limited","model":"m","usage":{"input_tokens":1}}}

event: content_block_start
data: {"index":0,"content_block":{"type":"text","text":"LIMITED_OUTPUT"}}

event: content_block_stop
data: {"index":0}

event: message_delta
data: {"delta":{"stop_reason":"max_tokens"}}

event: message_stop
data: {}

`)
	}))
	t.Cleanup(server.Close)
	reviewSettings(t, agentDir, server.URL)
	fixture := filepath.Join(work, "fixture.txt")
	writeAppFile(t, fixture, "original fixture text")
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--language", "zh", "--tools", "edit")
	waitLanguageEditorReady(t, q)
	q.write("limit fixture\r")
	q.wait("LIMITED_OUTPUT")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`edit[^\n]*fixture\.txt[^\n]*失\s*败`))
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`模\s*型\s*已\s*达\s*到\s*输\s*出\s*上\s*限[\s\S]*未\s*执\s*行\s*工\s*具\s*调\s*用`))
	waitLanguageEditorReady(t, q)
	q.write("/quit\r")
	q.finish()
	server.Close()
	if got := requests.count(); got != 2 {
		t.Fatalf("provider requests = %d, want tool call and follow-up", got)
	}
	var followUp struct {
		Messages []struct {
			Content []struct {
				Type      string `json:"type"`
				ToolUseID string `json:"tool_use_id"`
				IsError   bool   `json:"is_error"`
				Content   []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"content"`
		} `json:"messages"`
	}
	requests.mu.Lock()
	body := requests.bodies[1]
	requests.mu.Unlock()
	if err := json.Unmarshal(body, &followUp); err != nil {
		t.Fatal(err)
	}
	matches := 0
	for _, message := range followUp.Messages {
		for _, block := range message.Content {
			if block.Type != "tool_result" {
				continue
			}
			matches++
			if !block.IsError || block.ToolUseID != "edit-fixture" || len(block.Content) != 1 || block.Content[0].Text != "edit：未找到 oldText（编辑索引 0）" {
				t.Fatalf("follow-up lost the Chinese tool failure or changed its protocol fields: %+v", block)
			}
		}
	}
	if matches != 1 {
		t.Fatalf("follow-up contains %d tool results, want 1", matches)
	}
	if data, err := os.ReadFile(fixture); err != nil || string(data) != "original fixture text" {
		t.Fatalf("failed edit changed the file: %q, %v", data, err)
	}
}
