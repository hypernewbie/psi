package app

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/tools"
)

func TestSubagentParentGuidanceIsBoundedAndLocalized(t *testing.T) {
	view := subagentView{ID: "fixture", Status: subagentRunning, Report: "private progress", Answer: "private result"}
	for _, tc := range []struct{ language, marker string }{
		{config.LanguageEnglish, "Researcher status"},
		{config.LanguageChinese, "研究任务状态"},
	} {
		section, tools := subagentParentTools(tc.language, view)
		if !strings.Contains(section.Body, tc.marker) || !strings.Contains(section.Body, view.ID) || strings.Contains(section.Body, view.Report) || strings.Contains(section.Body, view.Answer) {
			t.Fatalf("unexpected researcher context for %s", tc.language)
		}
		for _, tool := range tools {
			if !strings.Contains(section.Body, tool.Name) {
				t.Errorf("guidance in %s omitted %s", tc.language, tool.Name)
			}
		}
	}
}

func TestSubagentWaitLeavesSteeringAndWorkerAlone(t *testing.T) {
	for _, queued := range []bool{true, false} {
		name := "future steering"
		if queued {
			name = "pending steering"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				controller, ctx, run := subagentWaitFixture(t)
				parent := agent.New(nil, nil, nil, nil)
				const input = "parent correction, not a researcher correction"
				if queued {
					parent.Steer(input)
				}
				result := make(chan tools.Result, 1)
				go func() {
					result <- controller.wait(t.Context(), subagentWaitInvocation(run.view.ID), parent.SteeringSignal)
				}()
				if !queued {
					synctest.Wait()
					parent.Steer(input)
				}
				got := <-result
				if got.IsError || !strings.Contains(got.Content[0].Text, "parent steering") || !strings.Contains(got.Content[0].Text, run.view.ID) {
					t.Fatalf("wait did not return the pending assignment: %+v", got)
				}
				if ctx.Err() != nil || controller.view().Status != subagentRunning {
					t.Fatal("interrupting the wait stopped the researcher")
				}
				if queued := parent.ClearSteering(); len(queued) != 1 || queued[0] != input {
					t.Fatal("wait consumed or duplicated parent steering")
				}
			})
		})
	}
}

func TestSubagentWaitTimeoutAndStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		controller, ctx, run := subagentWaitFixture(t)
		id := run.view.ID
		invocation := subagentWaitInvocation(id)
		noSteering := func() <-chan struct{} { return nil }
		for _, invalid := range []any{-1.0, 0.5, math.Inf(1), 1e30, nil, "0"} {
			invocation.Arguments["timeout_ms"] = invalid
			if got := controller.wait(t.Context(), invocation, noSteering); !got.IsError {
				t.Fatalf("accepted an invalid wait timeout: %v", invalid)
			}
		}
		for _, ms := range []float64{0, 3} {
			invocation.Arguments["timeout_ms"] = ms
			got := controller.wait(t.Context(), invocation, noSteering)
			if got.IsError || !strings.Contains(got.Content[0].Text, "timeout") || ctx.Err() != nil {
				t.Fatalf("timeout did not return a pending run: %+v", got)
			}
		}
		delete(invocation.Arguments, "timeout_ms")
		result := make(chan tools.Result, 1)
		go func() { result <- controller.wait(t.Context(), invocation, noSteering) }()
		synctest.Wait()
		if got := controller.stopTool(t.Context(), tools.Invocation{Arguments: map[string]any{"run_id": id}}); got.IsError || ctx.Err() == nil {
			t.Fatalf("stop tool did not cancel a run while a wait was pending: %+v", got)
		}
		controller.settle(run, true, true, subagentFrame{Status: subagentStatusFailed})
		if got := <-result; got.IsError || !strings.Contains(got.Content[0].Text, subagentStatusCancelled) {
			t.Fatalf("wait did not return the settled cancellation: %+v", got)
		}
	})
}

func TestSubagentAssignmentRejectsChangedRouteAndAuth(t *testing.T) {
	const route = "https://model.example.test/v1"
	const id = "fixture-route"
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	for _, tc := range []struct{ name, keyField, selectedRoute string }{
		{"route changed", `,"apiKey":"fixture-key"`, "https://different.example.test/v1"},
		{"required credential missing", `,"authHeader":true`, route},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeAppFile(t, path, `{"providers":{"fixture-route":{"api":"openai-completions","baseUrl":"`+route+`"`+tc.keyField+`,"models":[{"id":"m","contextWindow":32000,"maxTokens":4096}]}}}`)
			models, err := config.LoadModels(path)
			if err != nil {
				t.Fatal(err)
			}
			meta, err := models.SelectModel(id, "m")
			if err != nil {
				t.Fatal(err)
			}
			pinned := providerModel(id, meta)
			pinned.BaseURL = tc.selectedRoute
			selection := subagentSelection{
				subagentProfile: subagentProfile{cwd: dir, agentDir: dir},
				models:          models,
				live: agent.LiveSettings{Provider: subagentBenchmarkProvider{}, Model: pinned,
					Overrides: config.StartupOverrides{Provider: id, Model: "m"}},
			}
			if client, _, err := selection.assignmentClient(); err == nil {
				client.CloseIdle()
				t.Fatal("accepted an assignment after route or credential validation failed")
			}
		})
	}
}

func TestSubagentAdmissionNeedsParentRead(t *testing.T) {
	live := newLiveConfig()
	live.publish(agent.LiveSettings{Provider: subagentBenchmarkProvider{}}, nil, subagentProfile{})
	controller := newSubagentController(live)
	controller.enable()
	if controller.available() {
		t.Fatal("researcher tools advertised without parent read")
	}
	if _, run, _, err := controller.reserve(t.Context()); err == nil {
		run.cancel()
		t.Fatal("researcher was admitted without parent read")
	}
}

func TestSubagentAccountTransitionAdmission(t *testing.T) {
	controller, _, running := subagentWaitFixture(t)
	if _, err := controller.beginAccountChange(running.account, false); err == nil || !strings.Contains(err.Error(), "before changing this account") {
		t.Fatalf("expected an English account refusal during the assignment, got %v", err)
	}
	unrelated, err := controller.beginAccountChange("unrelated-fixture", false)
	if err != nil {
		t.Fatal(err)
	}
	if controller.view().Status != subagentRunning {
		t.Fatal("unrelated account change cancelled an assignment")
	}
	unrelated()
	controller.settle(running, true, true, subagentFrame{Status: subagentStatusCompleted, Text: "result"})
	change, err := controller.beginAccountChange(running.account, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controller.beginAccountChange("unrelated-fixture", true); err == nil || err.Error() != "请先完成当前账号操作。" {
		t.Fatalf("unexpected Chinese refusal during account change: %v", err)
	}
	if ctx, run, _, err := controller.reserve(t.Context()); err == nil {
		run.cancel()
		t.Fatalf("admitted an assignment during its account transition: %v", ctx.Err())
	}
	change()
	if _, run, _, err := controller.reserve(t.Context()); err != nil {
		t.Fatalf("account change did not release admission: %v", err)
	} else {
		run.cancel()
	}
}

func TestSubagentInteractiveAccountEntryPoints(t *testing.T) {
	const account = "deepseek"
	live := newLiveConfig()
	live.publish(agent.LiveSettings{Provider: subagentBenchmarkProvider{}, Model: provider.ModelMeta{Provider: account}}, nil, subagentProfile{read: true})
	controller := newSubagentController(live)
	controller.enable()
	r := testRuntime(t)
	console := authCommandConsole(t)
	r.lifecycle, r.researchers, r.state = &terminalLifecycle{console: console}, controller, StateIdle
	if err := r.loginCommand(account, console); err != nil {
		t.Fatal(err)
	}
	if _, run, _, err := controller.reserve(t.Context()); err == nil {
		run.cancel()
		t.Fatal("same-account assignment slipped through after login opened")
	}
	r.cancelLogin(console)
	ctx, run, _, err := controller.reserve(t.Context())
	if err != nil {
		t.Fatalf("cancelled login did not release admission: %v", err)
	}
	defer run.cancel()
	if !controller.accept(ctx, t.Context(), run) {
		t.Fatal("test assignment was not accepted")
	}
	const refusal = "更改此账号前，请停止研究子代理或等待其完成。"
	r.options.Language = config.LanguageChinese
	if err := r.loginCommand(account, console); err == nil || r.login != nil {
		t.Fatal("same-account login opened during an assignment")
	} else if err.Error() != refusal {
		t.Fatalf("unexpected Chinese login refusal: %v", err)
	}
	authPath := filepath.Join(r.agentDir, "auth.json")
	writeAppFile(t, authPath, `{"deepseek":{"type":"api_key","key":"synthetic-logout-fixture"}}`)
	var output strings.Builder
	if err := r.logoutCommand("", console, &output); err != nil {
		t.Fatal(err)
	}
	if r.selector == nil || r.selector.CredentialKinds[account] != provider.CredentialAPIKey {
		t.Fatal("fixture account was not offered for logout")
	}
	r.finishLogout(provider.StoredCredential{ProviderID: account, Kind: provider.CredentialAPIKey}, console, &output)
	credentials, err := provider.StoredCredentials(authPath)
	if err != nil || len(credentials) != 1 || !strings.Contains(output.String(), refusal) {
		t.Fatal("same-account logout was not refused after selection")
	}
	if err := r.loginCommand("zai", console); err != nil {
		t.Fatalf("unrelated account login was blocked: %v", err)
	}
	r.cancelLogin(console)
	if ctx.Err() != nil || controller.view().Status != subagentRunning {
		t.Fatal("unrelated account operation interfered with the assignment")
	}
}

func TestSubagentCorrectionRejectedBeforeHandoff(t *testing.T) {
	controller, _, run := subagentWaitFixture(t)
	link := newSubagentLink(run.view.ID)
	run.link = link
	run.view.Correction = &subagentCorrectionView{Command: 1, State: subagentCorrectionApplied}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got := controller.send(ctx, run.view.ID, "rejected correction")
	if !got.IsError || !strings.Contains(got.Content[0].Text, "not sent") {
		t.Errorf("known rejection was not reported: %+v", got)
	}
	if correction := controller.view().Correction; correction == nil || correction.Command != 1 || correction.State != subagentCorrectionApplied {
		t.Fatalf("known rejection replaced the previous correction: %+v", correction)
	}

	result := make(chan tools.Result, 1)
	go func() { result <- controller.send(t.Context(), run.view.ID, "next correction") }()
	select {
	case write := <-link.input:
		if !strings.Contains(string(write.data), `"command_id":2`) {
			t.Error("a rejected correction consumed a command ID")
		}
		close(write.done)
	case got := <-result:
		t.Fatalf("next correction did not reach the pipe: %+v", got)
	}
	if got := <-result; got.IsError {
		t.Fatalf("next correction was rejected: %+v", got)
	}
}

func TestSubagentCorrectionRejectedDuringSettlement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		controller, _, run := subagentWaitFixture(t)
		link := newSubagentLink(run.view.ID)
		run.link = link
		result := make(chan tools.Result, 1)
		go func() { result <- controller.send(t.Context(), run.view.ID, "rejected correction") }()
		// No input pump took the write. Settle first, then fail the handoff.
		synctest.Wait()
		controller.settle(run, true, true, subagentFrame{Status: subagentStatusCompleted, Text: "answer"})
		link.finishInput(nil)
		if got := <-result; !got.IsError {
			t.Fatalf("rejected correction appeared delivered: %+v", got)
		}
		if got := controller.view(); got.Status != subagentStatusCompleted || got.Correction != nil {
			t.Fatalf("retained result included a correction that was not sent: %+v", got)
		}
	})
}

func TestSubagentCorrectionDeliveryUnconfirmed(t *testing.T) {
	controller, _, run := subagentWaitFixture(t)
	link := newSubagentLink(run.view.ID)
	run.link = link
	result := make(chan tools.Result, 1)
	go func() { result <- controller.send(t.Context(), run.view.ID, "fixture correction") }()
	write := <-link.input
	if !strings.Contains(string(write.data), `"command_id":1`) {
		t.Fatal("correction frame lacks the command identity")
	}
	// The pump took ownership of the write, but its peer did not confirm it.
	close(link.inputDone)
	if got := <-result; got.IsError || !strings.Contains(got.Content[0].Text, `"state":"unknown"`) {
		t.Fatalf("uncertain delivery did not return its retained identity: %+v", got)
	}
	if got := controller.send(t.Context(), run.view.ID, "fixture correction"); !got.IsError {
		t.Fatal("accepted a resend while the preceding correction was unconfirmed")
	}
	controller.settle(run, true, true, subagentFrame{Status: subagentStatusFailed})
	if view := controller.view(); view.Correction.State != subagentCorrectionUnknown {
		t.Fatalf("failed run falsely confirmed the correction: %+v", view.Correction)
	}
}

func subagentWaitFixture(t *testing.T) (*subagentController, context.Context, *subagentRun) {
	t.Helper()
	live := newLiveConfig()
	live.publish(agent.LiveSettings{Provider: subagentBenchmarkProvider{}, Model: provider.ModelMeta{Provider: "fixture"}}, nil, subagentProfile{read: true})
	controller := newSubagentController(live)
	controller.enable()
	ctx, run, _, err := controller.reserve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(run.cancel)
	if !controller.accept(ctx, t.Context(), run) {
		t.Fatal("could not publish the wait test assignment")
	}
	return controller, ctx, run
}

func subagentWaitInvocation(id string) tools.Invocation {
	return tools.Invocation{Arguments: map[string]any{"run_ids": []any{id}, "mode": "all"}}
}
