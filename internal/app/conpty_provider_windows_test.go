//go:build windows

package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
)

const conptySkillPrompt = "before /skill:demo after"

func startConPTYTestProvider(t *testing.T, agentDir, pageURL string) (*httptest.Server, <-chan struct{}, chan struct{}, <-chan struct{}) {
	t.Helper()
	streamStarted := make(chan struct{})
	releaseStream := make(chan struct{})
	toolStarted := make(chan struct{})
	var requests atomic.Int32
	skillDir := filepath.Join(agentDir, "skills", "demo")
	skillPath := filepath.Join(skillDir, "SKILL.md")
	writeAppFile(t, skillPath, "---\nname: demo\ndescription: ConPTY fixture\n---\nDEMO_BODY\n")
	wantSkill := `<skill name="demo" location="` + skillPath + `">` + "\nReferences are relative to " + skillDir + ".\n\nDEMO_BODY\n</skill>"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "conpty-test-key" {
			t.Errorf("unexpected local provider request: path=%q", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read local provider request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flush, _ := w.(http.Flusher)
		emit := func(name string, data any) {
			encoded, err := json.Marshal(data)
			if err != nil {
				t.Errorf("encode synthetic SSE event: %v", err)
				return
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, encoded)
		}
		messageStart := func(id string) {
			emit("message_start", map[string]any{"message": map[string]any{
				"id": id, "model": "local-model", "usage": map[string]any{"input_tokens": 5},
			}})
		}
		messageEnd := func(reason string) {
			emit("message_delta", map[string]any{"delta": map[string]any{"stop_reason": reason}, "usage": map[string]any{"output_tokens": 2}})
			emit("message_stop", map[string]any{})
		}
		textBlockStart := func() {
			emit("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		}
		switch requests.Add(1) {
		case 1:
			var request struct {
				Messages []struct {
					Role    string `json:"role"`
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"messages"`
			}
			if err := json.Unmarshal(body, &request); err != nil {
				t.Errorf("decode skill prompt: %v", err)
			}
			var users []string
			for _, msg := range request.Messages {
				if msg.Role == "user" {
					for _, block := range msg.Content {
						if block.Type == "text" {
							users = append(users, block.Text)
						}
					}
				}
			}
			// The two shell commands earlier in this interaction also project
			// as user blocks. Require one prompt group at the end of history.
			if len(users) < 2 || !slices.Equal(users[len(users)-2:], []string{conptySkillPrompt, wantSkill}) ||
				slices.Contains(users[:len(users)-2], conptySkillPrompt) || slices.Contains(users[:len(users)-2], wantSkill) {
				t.Errorf("first request has %d user blocks; want one authored prompt and skill after shell history", len(users))
			}
			messageStart("stream-1")
			textBlockStart()
			emit("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": "STREAM_SENTINEL\n\nACTIVE_STREAM"}})
			flush.Flush()
			close(streamStarted)
			select {
			case <-releaseStream:
			case <-r.Context().Done():
				return
			}
			emit("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": " STREAM_FINISHED"}})
			emit("content_block_stop", map[string]any{"index": 0})
			messageEnd("end_turn")
		case 2:
			messageStart("tool-1")
			emit("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "tool_use", "id": "call-1", "name": "bash"}})
			emit("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": `{"command":"sleep 5"}`}})
			emit("content_block_stop", map[string]any{"index": 0})
			messageEnd("tool_use")
			flush.Flush()
			close(toolStarted)
		case 3:
			messageStart("tool-2")
			textBlockStart()
			emit("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": "TOOL_FINISHED"}})
			emit("content_block_stop", map[string]any{"index": 0})
			messageEnd("end_turn")
		case 4:
			messageStart("web-1")
			emit("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "tool_use", "id": "web-call", "name": "fetch_content"}})
			emit("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": fmt.Sprintf(`{"url":%q}`, pageURL)}})
			emit("content_block_stop", map[string]any{"index": 0})
			messageEnd("tool_use")
		case 5:
			messageStart("web-2")
			textBlockStart()
			emit("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": "WEB_FINISHED"}})
			emit("content_block_stop", map[string]any{"index": 0})
			messageEnd("end_turn")
		case 6:
			messageStart("quit")
			textBlockStart()
			emit("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": quitPartial}})
			flush.Flush()
			<-r.Context().Done()
		default:
			t.Error("unexpected extra provider request")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"local-model","compaction":{"enabled":false}}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"anthropic":{"baseUrl":"`+server.URL+`/v1","models":[{"id":"local-model","maxTokens":4096,"contextWindow":8192},{"id":"local-model-2","maxTokens":4096,"contextWindow":8192}]}}}`)
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"conpty-test-key"}}`)
	writeAppFile(t, filepath.Join(agentDir, "web-search.json"), `{"ssrf":{"allowRanges":["127.0.0.1/32"]}}`)
	return server, streamStarted, releaseStream, toolStarted
}
