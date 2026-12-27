//go:build localperf

package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
	"github.com/hypernewbie/psi/internal/webaccess"
)

// TestToolResultSessionComparison measures the actual main-loop request mix.
// It runs unchanged on the baseline and candidate. Summary calls are separate.
func TestToolResultSessionComparison(t *testing.T) {
	const middle = "SYNTHETIC_MID!"
	const webLast = "SYNTHETIC_WEB_LAST"
	const currentPrompt = "current compaction task"
	type sample struct{ total, tool int }
	var mainSends, summarySends, conditionalSends int
	for _, name := range []string{"accumulation", "direct-read", "shell-near-cap", "shell-retrieval", "large-shell", "web-batch", "ordinary-compaction", "overflow"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("TMPDIR", t.TempDir())
			store, err := session.New(session.OpenOptions{Cwd: dir, SessionDir: dir, AgentDir: dir, Persist: true})
			if err != nil {
				t.Fatal(err)
			}
			defer store.Unlock()
			cfg := Config{Model: modelMeta(), Thinking: "off", AutoCompact: name == "overflow", KeepRecentTokens: 12000}
			cfg.Model.ContextWindow = 100000
			names := []string{"bash", "read"}
			if name == "direct-read" || name == "ordinary-compaction" || name == "overflow" {
				names = []string{"read"}
			}
			cfg.Tools = tools.Definitions(names)
			var webHits atomic.Int32
			var urls []string
			if name == "web-batch" {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					webHits.Add(1)
					w.Header().Set("Content-Type", "text/plain")
					switch r.URL.Path {
					case "/bad":
						http.Error(w, "synthetic error", http.StatusInternalServerError)
					case "/one", "/two":
						io.WriteString(w, strings.Repeat("a", 30000))
					case "/last":
						io.WriteString(w, webLast)
					default:
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				for _, path := range []string{"/bad", "/one", "/two", "/last"} {
					urls = append(urls, server.URL+path)
				}
				client := webaccess.New(webaccess.Config{
					FetchEnabled: true, ContentEnabled: true, FetchMode: "raw", FetchModes: []string{"raw"},
					MaxInlineChars: 30000, CacheMaxEntries: webaccess.DefaultCacheEntries, CacheMaxBytes: webaccess.DefaultCacheBytes,
					AllowRanges: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
				})
				defer client.CloseIdle()
				cfg.Tools = client.Definitions()
				names = []string{webaccess.ToolFetch, webaccess.ToolContent}
				cfg.InternalTools = make(map[string]InternalToolHandler)
				for _, def := range cfg.Tools {
					cfg.InternalTools[def.Name] = func(ctx context.Context, inv tools.Invocation) tools.Result {
						return client.Dispatch(webaccess.WithRetrievalDisplay(ctx, true), inv)
					}
				}
			}
			cfg.Sections = config.BuildPromptSections("/synthetic/workspace", nil, nil, names, "", false, nil)
			cfg.System = config.RenderSections(cfg.Sections)
			const start, end = "SYNTHETIC_START", "SYNTHETIC_END"
			const size = 50080
			midStart := size/2 - len(middle)/2
			fixture := start + strings.Repeat("a", midStart-len(start)-1) + "\n" + middle + "\n"
			fixture += strings.Repeat("z", size-len(fixture)-len(end)) + end
			writeFileFor(t, dir, "fixture.txt", fixture)
			writeFileFor(t, dir, "small.txt", strings.Repeat("s", 4096))
			writeFileFor(t, dir, "large.txt", strings.Repeat("猫", 96*1024/len("猫")))
			for _, id := range []string{"read-a", "read-b"} {
				head, mid, tail := id+"-head", id+"-middle", id+"-tail"
				body := head + strings.Repeat("A", 8*1024-len(head)) + mid
				body += strings.Repeat("Z", 16*1024-len(body)-len(tail)) + tail
				writeFileFor(t, dir, id+".txt", body)
			}
			if name == "overflow" {
				cfg.KeepRecentTokens = 1
			}
			if name == "ordinary-compaction" || name == "overflow" {
				if _, err := store.AppendMessage(userMsg("older request")); err != nil {
					t.Fatal(err)
				}
				if _, err := store.AppendMessage(toSessionAssistant(&provider.Response{Text: "older answer", StopReason: "stop"}, cfg)); err != nil {
					t.Fatal(err)
				}
			}
			var rows []sample
			var summaries int
			var wantIDs []string
			var wantRuns []string
			var retrieved bool
			var turn int
			answer := &provider.Response{Text: "synthetic answer", StopReason: "stop"}
			call := func(blocks ...provider.Block) (*provider.Response, error) {
				for _, b := range blocks {
					wantIDs = append(wantIDs, b.ID)
					wantRuns = append(wantRuns, b.ID)
				}
				return batchResponse(blocks...), nil
			}
			shell := func(id, command string) provider.Block {
				return provider.Block{Type: "toolCall", ID: id, Name: "bash", Arguments: map[string]any{"command": command}}
			}
			fake := reviewProvider(func(_ context.Context, req provider.Request, _ func(provider.Delta)) (*provider.Response, error) {
				if req.System == summarizationSystemPrompt {
					summaries++
					if len(req.Tools) != 0 || (name != "ordinary-compaction" && name != "overflow") || summaries > 2 {
						return nil, fmt.Errorf("unexpected summary call %d", summaries)
					}
					input, err := json.Marshal(req.Messages)
					if err != nil {
						return nil, err
					}
					t.Logf("summary case=%s ordinal=%d input_sha256=%x", name, summaries, sha256.Sum256(input))
					return &provider.Response{Text: "summary part", StopReason: "stop"}, nil
				}
				snapshot, err := store.ContextSnapshot()
				if err != nil {
					return nil, err
				}
				b := ContextBreakdown(snapshot, cfg)
				var ids, toolNames []string
				for _, def := range req.Tools {
					toolNames = append(toolNames, def.Name)
				}
				var tokens int
				texts := make(map[string]string)
				for _, msg := range req.Messages {
					if msg.Role != "toolResult" {
						continue
					}
					if msg.IsError || len(msg.Content) != 1 || msg.Content[0].Type != "text" {
						return nil, fmt.Errorf("unexpected tool outcome for %s", msg.ToolCallID)
					}
					text := msg.Content[0].Text
					ids = append(ids, msg.ToolCallID)
					texts[msg.ToolCallID] = text
					tokens += len(text)/4 + 5
				}
				if !slices.Equal(ids, wantIDs) || !slices.Equal(toolNames, names) || b.Incomplete || b.RepairCount != 0 || b.ToolResults != tokens {
					return nil, fmt.Errorf("inconsistent request: ids=%v want=%v tools=%v want=%v incomplete=%t repairs=%d tool estimate=%d sent estimate=%d", ids, wantIDs, toolNames, names, b.Incomplete, b.RepairCount, b.ToolResults, tokens)
				}
				n := len(rows) + 1
				kind := "main"
				if name == "overflow" && n == 2 {
					kind = "overflow-rejected"
				} else if name == "overflow" && n == 3 {
					kind = "overflow-retry"
				}
				t.Logf("request case=%s ordinal=%d type=%s ids=%v tools=%v tool=%d system=%d definitions=%d total=%d", name, n, kind, ids, toolNames, tokens, b.CategoryTokens(ContextCategorySystemPrompt), b.ToolDefinitions, b.CompositionTotal)
				rows = append(rows, sample{b.CompositionTotal, tokens})
				if (name == "ordinary-compaction" && n >= 2 || name == "overflow" && n == 2) && tokens != 8202 {
					return nil, fmt.Errorf("unpruned pair estimate = %d, want 8202", tokens)
				}
				spill := func(text string) string {
					_, path, ok := strings.Cut(text, "[Output truncated. Full output: ")
					if !ok {
						return ""
					}
					path, _ = strings.CutSuffix(path, "]")
					t.Logf("handle case=%s ordinal=%d type=spill bytes=%d", name, n, len(path))
					return path
				}
				switch name {
				case "accumulation":
					if n == 2*turn-1 {
						return call(shell(fmt.Sprintf("small-%d", turn), "head -c 4096 small.txt"))
					}
					if n == 2*turn && tokens == turn*(4096/4+5) {
						return answer, nil
					}
				case "direct-read":
					if n == 1 {
						return call(readCall("direct", "fixture.txt"))
					}
					if n == 2 && texts["direct"] == fixture && tokens == 12525 {
						return answer, nil
					}
				case "shell-near-cap", "shell-retrieval", "large-shell":
					if n == 1 {
						if name == "large-shell" {
							return call(shell("shell", "head -c 98304 large.txt"))
						}
						return call(shell("shell", "head -c 50080 fixture.txt"))
					}
					path := spill(texts["shell"])
					if n == 2 && name == "shell-retrieval" && !strings.Contains(texts["shell"], middle) {
						if path == "" || filepath.Dir(path) != os.TempDir() {
							return nil, fmt.Errorf("missing or unsafe spill")
						}
						retrieved = true
						return call(readCall("recover", path))
					}
					if name == "shell-retrieval" {
						if n == 2 || (n == 3 && retrieved && texts["recover"] == fixture) {
							return answer, nil
						}
					} else if n == turn+1 {
						return answer, nil
					}
				case "web-batch":
					if n == 1 {
						return call(provider.Block{Type: "toolCall", ID: "web", Name: webaccess.ToolFetch, Arguments: map[string]any{"urls": urls, "mode": "raw"}})
					}
					for line := range strings.SplitSeq(texts["web"], "\n") {
						if id, ok := strings.CutPrefix(line, "responseId: "); ok && id != "" {
							t.Logf("handle case=%s ordinal=%d type=response-id bytes=%d", name, n, len(id))
							if n == 2 && strings.Contains(texts["web"], "500") {
								return call(provider.Block{Type: "toolCall", ID: "web-last", Name: webaccess.ToolContent, Arguments: map[string]any{"responseId": id, "urlIndex": 3}})
							}
							break
						}
					}
					if n == 3 && strings.Contains(texts["web-last"], webLast) && webHits.Load() == 4 {
						return answer, nil
					}
				case "ordinary-compaction", "overflow":
					if n == 1 {
						return call(readCall("read-a", "read-a.txt"), readCall("read-b", "read-b.txt"))
					}
					if name == "overflow" && n == 2 {
						return nil, &provider.ProviderError{Kind: provider.ErrContextLimit, Status: 400, Message: "synthetic context limit"}
					}
					if name == "overflow" && (n == 3 || (n == 4 && turn == 2)) || name == "ordinary-compaction" && (n == 2 || (n == 3 && turn == 2)) {
						return answer, nil
					}
				}
				return nil, fmt.Errorf("unexpected main send %d for case %s turn %d", n, name, turn)
			})
			var runs []string
			loop := New(store, tools.NewRegistry(dir), fake, func(e event.Event) {
				if e.Type == event.ToolStart {
					runs = append(runs, e.ToolCallID)
				}
			})
			submit := func(prompt string) {
				t.Helper()
				turn++
				if err := loop.Submit(t.Context(), prompt, cfg); err != nil {
					t.Fatal(err)
				}
			}
			wantMain, wantSummary := 0, 0
			switch name {
			case "accumulation":
				for i := range 8 {
					submit(fmt.Sprintf("small result %d", i+1))
				}
				wantMain = 16
			case "direct-read", "shell-retrieval", "web-batch":
				submit("inspect the synthetic result")
				wantMain = 2
				if retrieved {
					conditionalSends++
				}
				if retrieved || name == "web-batch" {
					wantMain++
				}
			case "shell-near-cap", "large-shell":
				submit("inspect the synthetic result")
				submit("first follow-up")
				submit("second follow-up")
				wantMain = 4
			case "ordinary-compaction", "overflow":
				submit(currentPrompt + strings.Repeat("p", 20*1024-len(currentPrompt)))
				if name == "ordinary-compaction" {
					prepared, err := loop.CheckCompaction(cfg)
					if err != nil || prepared.Disposition != CompactionEligible || prepared.SplitTurn {
						t.Fatalf("unexpected ordinary compaction cut: disposition=%s split=%t messages=%d err=%v", prepared.Disposition, prepared.SplitTurn, len(prepared.Messages), err)
					}
					var promptID string
					for _, entry := range store.Entries() {
						if entry.Kind == "message" && entry.Message.Message.User != nil {
							if content, ok := entry.Message.Message.User.Content.(string); ok && strings.HasPrefix(content, currentPrompt) {
								promptID = entry.ID()
							}
						}
					}
					if promptID == "" || prepared.FirstKeptEntryID != promptID {
						t.Fatal("ordinary compaction did not cut at the current prompt")
					}
					if err := loop.Compact(t.Context(), cfg, ""); err != nil {
						t.Fatal(err)
					}
					wantMain, wantSummary = 3, 1
				} else {
					wantMain, wantSummary = 4, 2
				}
				submit("follow-up after compaction")
			}
			if !slices.Equal(runs, wantRuns) || len(rows) != wantMain || summaries != wantSummary {
				t.Fatalf("main=%d/%d summary=%d/%d executions=%v/%v", len(rows), wantMain, summaries, wantSummary, runs, wantRuns)
			}
			var cumulative, toolTotal, peak int
			for _, row := range rows {
				cumulative += row.total
				toolTotal += row.tool
				peak = max(peak, row.total)
			}
			mainSends += len(rows)
			summarySends += summaries
			t.Logf("session case=%s main=%d summary=%d tool=%d peak=%d last=%d total=%d", name, len(rows), summaries, toolTotal, peak, rows[len(rows)-1].total, cumulative)
		})
	}
	if mainSends != 38+conditionalSends || summarySends != 3 {
		t.Fatalf("comparison totals: main=%d want=%d summary=%d want=3", mainSends, 38+conditionalSends, summarySends)
	}
}
