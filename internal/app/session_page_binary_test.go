//go:build unix

package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hypernewbie/psi/internal/session"
)

// Only the provider-visible text can drive the next call. RPC events and
// stored tool details are intentionally unavailable to this reader.
type pageWireResult struct {
	Type    string
	ID      string `json:"tool_use_id"`
	Failed  bool   `json:"is_error"`
	Content []struct{ Type, Text string }
}

func latestPageResults(body []byte) ([]pageWireResult, error) {
	var req struct {
		Messages []struct{ Content json.RawMessage }
	}
	if err := json.Unmarshal(body, &req); err != nil || len(req.Messages) == 0 {
		return nil, fmt.Errorf("missing messages: %v", err)
	}
	var results []pageWireResult
	if err := json.Unmarshal(req.Messages[len(req.Messages)-1].Content, &results); err != nil {
		return nil, err
	}
	for _, r := range results {
		if r.Type != "tool_result" || len(r.Content) != 1 || r.Content[0].Type != "text" {
			return nil, fmt.Errorf("invalid result for %q", r.ID)
		}
	}
	return results, nil
}

func pageToolCalls(w http.ResponseWriter, turn int, calls ...map[string]any) {
	fmt.Fprint(w, "event: message_start\ndata: {\"message\":{\"id\":\"synthetic\",\"model\":\"m\",\"usage\":{\"input_tokens\":1}}}\n\n")
	for i, args := range calls {
		block, _ := json.Marshal(map[string]any{"index": i, "content_block": map[string]any{"type": "tool_use", "id": fmt.Sprintf("history_%d_%d", turn, i), "name": "read_session", "input": args}})
		fmt.Fprintf(w, "event: content_block_start\ndata: %s\n\nevent: content_block_stop\ndata: {\"index\":%d}\n\n", block, i)
	}
	fmt.Fprint(w, "event: message_delta\ndata: {\"delta\":{\"stop_reason\":\"tool_use\"}}\n\nevent: message_stop\ndata: {}\n\n")
}

func runPageRPC(t *testing.T, f *quitFixture, file string, respond func(int, []byte) []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	turn := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		turn++
		w.Header().Set("Content-Type", "text/event-stream")
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		} else if calls := respond(turn, body); len(calls) > 0 {
			pageToolCalls(w, turn, calls...)
			return
		}
		fmt.Fprint(w, rpcCompactSSEText("recovered"))
	}))
	defer server.Close()
	reviewSettings(t, f.agentDir, server.URL)
	child := startRPCChild(t, f, "--no-mcp", "--no-skills", "--no-context-files", "--session", file)
	child.send(map[string]any{"type": "prompt", "id": "recover", "message": "Find the missing detail"})
	objects := child.log.waitObjects(t, "agent_settled", func(objects []map[string]any) bool { return hasEvent(objects, "agent_settled", nil) })
	child.closeStdin()
	child.waitExit()
	if responseByID(objects, "recover")["success"] != true || !hasEvent(objects, "agent_settled", map[string]any{"aborted": false}) || !strings.Contains(child.log.rawString(), "recovered") {
		t.Fatal("recovery did not finish successfully")
	}
}

func TestActualReadSessionPage(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("requires -psi-test-binary")
	}
	f := &quitFixture{home: t.TempDir(), work: t.TempDir()}
	f.agentDir = filepath.Join(f.home, "agent")
	store, err := session.New(session.OpenOptions{Persist: true, Cwd: f.work, AgentDir: f.agentDir, SessionDir: filepath.Join(f.home, "sessions")})
	if err != nil {
		t.Fatal(err)
	}
	root, err := store.AppendMessage(agentMessageUser("seed"))
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := store.AppendMessage(agentMessageUser("sibling-only"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Branch(root); err != nil {
		t.Fatal(err)
	}
	const fact = "MIDDLE-FIND-741"
	source := strings.Repeat("a", 24000) + fact + strings.Repeat("b", 24000)
	call, id := seedHistoryPair(t, store, source)
	kept, err := store.AppendMessage(agentMessageUser("kept"))
	if err != nil {
		t.Fatal(err)
	}
	legacy := &session.SystemMessage{Role: "system", Content: "declaration-only", ToolsAdded: []session.Tool{{Name: "read_session", Parameters: json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["list","search","read"]}}}`)}}}
	checkpoint, err := store.AppendCompaction("summary", kept, 12000, legacy)
	if err != nil {
		t.Fatal(err)
	}
	file := store.File()
	store.Unlock()
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var initial []byte
	var recovered strings.Builder
	offset := 0
	done := false
	runPageRPC(t, f, file, func(turn int, body []byte) []map[string]any {
		if turn == 1 {
			initial = body
			if bytes.Contains(body, []byte(fact)) {
				t.Error("compacted fact leaked")
				return nil
			}
			return []map[string]any{{"action": "read", "startEntryId": id, "endEntryId": id, "maxTokens": 8000}}
		}
		results, err := latestPageResults(body)
		if done || turn > 7 || err != nil || len(results) != 1 || results[0].ID != fmt.Sprintf("history_%d_0", turn-1) {
			t.Errorf("unexpected turn %d: %v", turn, err)
			return nil
		}
		text := results[0].Content[0].Text
		if results[0].Failed {
			t.Errorf("history call failed: %.160s", text)
			return nil
		}
		if turn == 2 {
			if !strings.Contains(text, call) || !strings.Contains(text, id) || strings.Contains(text, fact) {
				t.Error("paired read did not clip the middle")
				return nil
			}
			return []map[string]any{{"action": "page", "entryId": id}}
		}
		line, payload, ok := strings.Cut(text, "\n\n")
		var header map[string]any
		if !ok || json.Unmarshal([]byte(line), &header) != nil || len(header) != 4 || header["entryId"] != id || header["offset"] != float64(offset) || header["total"] != float64(len(source)) || payload == "" || (offset == 0 && strings.Contains(payload, fact)) {
			t.Error("invalid page or fact not in continuation")
			return nil
		}
		recovered.WriteString(payload)
		next, present := header["nextOffset"]
		if present && next == nil {
			done = true
			return nil
		}
		if turn == 7 || next != float64(recovered.Len()) {
			t.Error("missing or invalid continuation")
			return nil
		}
		offset = int(next.(float64))
		return []map[string]any{{"action": "page", "entryId": id, "offset": offset}}
	})
	if !done || recovered.String() != source {
		t.Fatalf("reconstructed %d of %d bytes", recovered.Len(), len(source))
	}
	var request struct {
		Tools []struct {
			Name   string
			Schema json.RawMessage `json:"input_schema"`
		}
	}
	if err := json.Unmarshal(initial, &request); err != nil || len(request.Tools) != 1 || request.Tools[0].Name != "read_session" {
		t.Fatalf("wrong resumed tools: %v", err)
	}
	for _, field := range []string{`"page"`, `"entryId"`, `"offset"`} {
		if !bytes.Contains(request.Tools[0].Schema, []byte(field)) {
			t.Errorf("missing schema field %s", field)
		}
	}
	// A fresh process must recover the same active branch from disk.
	ids := []string{root, call, checkpoint, sibling}
	want := map[string]string{"history_1_0": "seed", "history_1_1": "visible 🐈", "history_1_2": "summary"}
	denied := false
	runPageRPC(t, f, file, func(turn int, body []byte) []map[string]any {
		if turn == 1 {
			var calls []map[string]any
			for _, entry := range ids {
				calls = append(calls, map[string]any{"action": "page", "entryId": entry})
			}
			return calls
		}
		results, err := latestPageResults(body)
		if turn != 2 || err != nil || len(results) != len(ids) {
			t.Errorf("unexpected batch on turn %d: %v", turn, err)
			return nil
		}
		for _, result := range results {
			text := result.Content[0].Text
			if result.ID == "history_1_3" {
				denied = result.Failed && len(text) < 160 && !strings.Contains(text, "sibling-only") && !strings.Contains(text, sibling)
				continue
			}
			_, payload, ok := strings.Cut(text, "\n\n")
			if result.Failed || !ok || payload != want[result.ID] {
				t.Errorf("wrong page for %s: %.100s", result.ID, text)
			}
			delete(want, result.ID)
		}
		return nil
	})
	if !denied || len(want) != 0 {
		t.Fatal("missing pages or sibling not denied")
	}
	reopened, err := session.OpenFile(file, f.work, false)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.HasPrefix(after, original) || reopened.GetEntry(call) == nil || reopened.GetEntry(id) == nil {
		t.Fatalf("original records changed: %v", err)
	}
}
