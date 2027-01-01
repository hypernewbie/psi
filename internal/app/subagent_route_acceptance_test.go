//go:build acceptance && (unix || windows)

package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
)

func TestSubagentProviderRoutes(t *testing.T) {
	binary := subagentAcceptanceBinary(t)
	const fixtureToken = "synthetic-rotated-route"
	const fixtureReport = "Synthetic report on the provider route."
	const fixtureAnswer = "Synthetic route finished."
	const reportArgs = `{"text":"` + fixtureReport + `"}`
	const opaque = "synthetic-opaque-replay"
	const googleOpaque = "Zml4dHVyZS1zaWduYXR1cmU=" // base64 for fixture-signature
	event := func(kind, body string) string {
		if body == `{}` {
			return "event: " + kind + "\ndata: " + `{"type":"` + kind + `"}` + "\n\n"
		}
		return "event: " + kind + "\ndata: " + `{"type":"` + kind + `",` + strings.TrimPrefix(body, "{") + "\n\n"
	}
	responses := func(items ...string) string {
		var out strings.Builder
		for i, item := range items {
			body := fmt.Sprintf(`{"output_index":%d,"item":%s}`, i, item)
			out.WriteString(event("response.output_item.added", body))
			out.WriteString(event("response.output_item.done", body))
		}
		out.WriteString(event("response.completed", `{"response":{"id":"route-response","status":"completed","output":[`+strings.Join(items, ",")+"]}}"))
		return out.String()
	}
	anthropic := func(stop string, blocks ...string) string {
		var out strings.Builder
		out.WriteString(event("message_start", `{"message":{"id":"route-response","model":"claude-sonnet-4-5","usage":{"input_tokens":10}}}`))
		for i, block := range blocks {
			out.WriteString(event("content_block_start", fmt.Sprintf(`{"index":%d,"content_block":%s}`, i, block)))
			out.WriteString(event("content_block_stop", fmt.Sprintf(`{"index":%d}`, i)))
		}
		out.WriteString(event("message_delta", `{"delta":{"stop_reason":"`+stop+`"},"usage":{"output_tokens":3}}`))
		out.WriteString(event("message_stop", `{}`))
		return out.String()
	}
	chatCall := subagentToolCallSSE(t, "router001", "agent_report", map[string]any{"text": fixtureReport})
	chatAnswer := subagentCompletionSSE(fixtureAnswer)
	responsesCall := responses(`{"id":"rs_test","type":"reasoning","summary":[],"encrypted_content":"`+opaque+`"}`,
		`{"id":"fc_test","type":"function_call","call_id":"call_fixture","name":"agent_report","arguments":"{\"text\":\"`+fixtureReport+`\"}"}`)
	responsesAnswer := responses(`{"id":"msg_test","type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"` + fixtureAnswer + `"}]}`)
	googleCall := "data: " + `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"agent_report","args":` + reportArgs + `},"thoughtSignature":"` + googleOpaque + `"}]},"finishReason":"STOP"}]}` + "\n\n"
	googleAnswer := "data: " + `{"candidates":[{"content":{"role":"model","parts":[{"text":"` + fixtureAnswer + `"}]},"finishReason":"STOP"}]}` + "\n\n"
	for _, tc := range []struct {
		name, api, model, path, authHeader, authValue string
		call, answer, replay, opaqueValue             string
	}{
		{"Anthropic", "anthropic-messages", "claude-sonnet-4-5", "/v1/messages", "x-api-key", fixtureToken,
			anthropic("tool_use", `{"type":"thinking","thinking":"fixture reasoning","signature":"`+opaque+`"}`, `{"type":"tool_use","id":"router001","name":"agent_report","input":`+reportArgs+`}`),
			anthropic("end_turn", `{"type":"text","text":"`+fixtureAnswer+`"}`), `"tool_use_id":"router001"`, opaque},
		{"Completions", "openai-completions", "route-model", "/chat/completions", "Authorization", "Bearer " + fixtureToken, chatCall, chatAnswer, `"tool_call_id":"router001"`, ""},
		{"Google", "google-generative-ai", "gemini-2.5-pro", "/models/gemini-2.5-pro:streamGenerateContent", "x-goog-api-key", fixtureToken, googleCall, googleAnswer, `"functionResponse"`, googleOpaque},
		{"Responses", "openai-responses", "gpt-route-model", "/responses", "Authorization", "Bearer " + fixtureToken, responsesCall, responsesAnswer, `"type":"function_call_output"`, opaque},
		{"Codex", "openai-codex-responses", "gpt-route-model", "/codex/responses", "Authorization", "Bearer " + fixtureToken, responsesCall, responsesAnswer, `"type":"function_call_output"`, opaque},
		{"Mistral", "mistral-conversations", "route-model", "/v1/chat/completions", "Authorization", "Bearer " + fixtureToken, chatCall, chatAnswer, `"tool_call_id":"router001"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dirs := subagentAcceptanceSetup(t)
			providerID := "fixture-route"
			if tc.name == "Codex" {
				providerID = "openai-codex"
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != tc.path || r.Header.Get(tc.authHeader) != tc.authValue || r.Header.Get("X-Fixture-Route") != "pinned" || (tc.name == "Codex" && r.Header.Get("chatgpt-account-id") != "fixture-account") {
					t.Error("wrong route, auth, or configured header")
				}
				raw, err := io.ReadAll(r.Body)
				body := string(raw)
				if err != nil || !json.Valid(raw) || !strings.Contains(body, "agent_report") {
					t.Error("invalid model request or absent tool definition")
				}
				priority := tc.name == "Responses" || tc.name == "Codex"
				if strings.Contains(body, `"service_tier":"priority"`) != priority {
					t.Error("wrong service tier")
				}
				if priority && !strings.Contains(body, `"effort":"low"`) {
					t.Error("pinned reasoning effort missing")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				switch n {
				case 1:
					_, _ = io.WriteString(w, tc.call)
				case 2:
					if !strings.Contains(body, tc.replay) || !strings.Contains(body, subagentReportResultText(config.LanguageEnglish, "delivered")) || !strings.Contains(body, tc.opaqueValue) {
						t.Error("tool result or opaque replay metadata missing")
					}
					_, _ = io.WriteString(w, tc.answer)
				default:
					t.Error("unexpected route retry")
					http.Error(w, "unexpected request", http.StatusBadRequest)
				}
			}))
			t.Cleanup(server.Close)
			key := `,"apiKey":"` + fixtureToken + `"`
			if tc.name == "Codex" {
				key = ""
				dirs.wantAuth = fmt.Sprintf(`{"openai-codex":{"type":"oauth","access":%q,"refresh":"fixture-refresh","accountId":"fixture-account","expires":%d}}`, fixtureToken, time.Now().Add(time.Hour).UnixMilli())
				writeAppFile(t, filepath.Join(dirs.agentDir, "auth.json"), dirs.wantAuth)
			}
			modelsPath := filepath.Join(dirs.config, "models.json")
			writeAppFile(t, modelsPath, fmt.Sprintf(`{"providers":{%q:{"api":%q,"baseUrl":%q,"headers":{"X-Fixture-Route":"pinned"}%s,"models":[{"id":%q,"reasoning":true,"contextWindow":32000,"maxTokens":4096}]}}}`,
				providerID, tc.api, server.URL, key, tc.model))
			models, err := config.LoadModels(modelsPath)
			if err != nil {
				t.Fatal(err)
			}
			meta, err := models.SelectModel(providerID, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			start := subagentTestStart("worker-route", subagentMaxDeadline.Milliseconds())
			start.Language = config.LanguageEnglish
			start.Thinking = "low"
			start.Model = subagentStartModelFrom(providerModel(providerID, meta))
			proc, ctx := subagentAcceptanceLaunch(t, binary, dirs, start)
			frames := subagentAcceptanceFrames(t, proc, ctx)
			exit := proc.wait()
			if !exit.Exited || exit.Code != 0 || calls.Load() != 2 || len(frames) != 3 || frames[1].Text != fixtureReport || frames[2].Text != fixtureAnswer {
				t.Fatalf("route did not deliver report and answer; calls=%d frame_count=%d exit=%d", calls.Load(), len(frames), exit.Code)
			}
			subagentAcceptanceAssertEmpty(t, dirs)
		})
	}
}
