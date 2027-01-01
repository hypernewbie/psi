//go:build acceptance && (unix || windows)

package app

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

func TestSubagentStopDuringOAuthRotation(t *testing.T) {
	binary := subagentAcceptanceBinary(t)
	const model = "gpt-6.1-sol"
	for _, account := range []string{"openai", "openai-codex"} {
		t.Run(account, func(t *testing.T) {
			dirs := subagentAcceptanceSetup(t)
			t.Setenv("OPENAI_API_KEY", "")
			authPath := filepath.Join(dirs.agentDir, "auth.json")
			writeAppFile(t, authPath, fmt.Sprintf(`{%q:{"type":"oauth","access":"expired-fixture","refresh":"fixture-refresh","expires":1,"clientId":"fixture-client","accountId":"fixture-account"}}`, account))
			models := &config.ModelsFile{}
			meta, err := models.SelectModel(account, model)
			if err != nil {
				t.Fatal(err)
			}
			settings := agent.LiveSettings{Model: providerModel(account, meta), Thinking: "off", Provider: subagentBenchmarkProvider{},
				Overrides: config.StartupOverrides{Provider: account, Model: model}}
			live := newLiveConfig()
			live.publish(settings, models, subagentProfile{cwd: dirs.work, agentDir: dirs.agentDir, read: true})
			controller := newSubagentController(live)
			controller.enable()
			ctx, run, selection, err := controller.reserve(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer run.cancel()
			client, request, err := selection.assignmentClient()
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdle()
			start := subagentTestStart(run.view.ID, subagentMaxDeadline.Milliseconds())
			start.Model = subagentStartModelFrom(request.Model)
			start.Thinking = "off"
			request.System = config.RenderSections(subagentWorkerSections(dirs.work, start))
			request.Tools = subagentWorkerTools(start)
			started, release := make(chan struct{}), make(chan struct{})
			finish := sync.OnceFunc(func() { close(release) })
			var exchanges, submissions atomic.Int32
			const answer = `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"fixture-message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"parent still works"}]}}

data: {"type":"response.completed","response":{"id":"fixture-response","status":"completed"}}

`
			transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				if strings.HasSuffix(req.URL.Path, "/token") {
					if exchanges.Add(1) != 1 {
						return nil, fmt.Errorf("repeated fixture exchange")
					}
					close(started)
					<-release
					if err := req.Context().Err(); err != nil {
						return nil, err
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"access_token":"rotated-fixture-access","refresh_token":"rotated-fixture-refresh","scope":"chatgpt.tokens.use.direct","expires_in":3600}`))}, nil
				}
				submissions.Add(1)
				if req.Header.Get("Authorization") != "Bearer rotated-fixture-access" {
					return nil, fmt.Errorf("fixture request did not use saved rotation")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(answer))}, nil
			})
			switch client := client.(type) {
			case *provider.ResponsesClient:
				client.HTTP.Transport = transport
			case *provider.CodexClient:
				client.HTTP.Transport = transport
			default:
				t.Fatal("wrong assignment OAuth client")
			}
			proc, err := launchSubagentWorker(ctx, subagentLaunchSpec{Executable: binary, Dir: dirs.work, Start: start})
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				accepted := false
				final, settled := serveSubagent(ctx, proc, client, request, func(frame subagentFrame) bool {
					if frame.Type == subagentFrameAccepted {
						accepted = controller.accept(ctx, t.Context(), run)
						return accepted
					}
					return true
				})
				controller.settle(run, accepted, settled, final)
			}()
			defer func() {
				run.cancel()
				finish()
				<-run.done
			}()
			waitSubagentInteractiveEvent(t, started, "worker OAuth exchange")
			if !controller.stop(run.view.ID) {
				t.Fatal("could not stop the researcher")
			}
			waitSubagentInteractiveEvent(t, proc.leaderDone, "researcher exit while refresh is held")
			if _, err := controller.beginAccountChange(account, false); err == nil || !controller.occupied() {
				t.Fatal("released account or worker slot before the exchange settled")
			}
			finish()
			waitSubagentInteractiveEvent(t, run.done, "settlement after token rotation")
			if controller.occupied() || controller.view().Status != subagentStatusCancelled || submissions.Load() != 0 {
				t.Fatal("stopped researcher did not cleanly settle without a model submission")
			}
			var parent provider.Provider
			if account == "openai" {
				c := provider.NewResponsesClient(meta.BaseURL, "", 0, 0)
				c.HTTP.Transport = transport
				c.ResolveAuth = (&provider.OpenAIAuth{Path: authPath, HTTP: c.HTTP}).Get
				parent = c
			} else {
				c := provider.NewCodexClient(meta.BaseURL, authPath, 0, 0)
				c.HTTP.Transport = transport
				parent = c
			}
			defer parent.CloseIdle()
			request.Messages = []provider.Message{{Role: "user", Content: []provider.Block{{Type: "text", Text: "A parent request after rotation."}}}}
			response, err := parent.Send(t.Context(), request, nil)
			if err != nil || response.Text != "parent still works" || submissions.Load() != 1 || exchanges.Load() != 1 {
				t.Fatalf("parent could not use the saved rotation: %v", err)
			}
		})
	}
}
