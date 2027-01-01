package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/tools"
)

func TestSubagentParentGuidanceIsBoundedAndLocalized(t *testing.T) {
	const report, answer = "private progress", "private result"
	var views []subagentView
	for i := range subagentParallelLimit + subagentHistoryLimit {
		status := subagentRunning
		if i >= subagentParallelLimit {
			status = subagentStatusCompleted
		}
		views = append(views, subagentView{ID: fmt.Sprintf("fixture-%02d", i), Status: status, Report: strings.Repeat(report, 512), Answer: strings.Repeat(answer, 512)})
	}
	for _, tc := range []struct {
		name, language, marker, fileMarker, readOnlyMarker string
		files                                              bool
		parentTools, allowed                               []string
	}{
		{"english read-only", config.LanguageEnglish, "Researcher status", "File mode is enabled", "read-only research", false, nil, nil},
		{"chinese read-only", config.LanguageChinese, "研究任务状态", "文件模式已启用", "只读研究", false, nil, nil},
		{"english file mode", config.LanguageEnglish, "Researcher status", "File mode is enabled", "read-only research", true, []string{tools.Read, tools.Edit}, []string{tools.Read, tools.Edit}},
		{"chinese file mode", config.LanguageChinese, "研究任务状态", "文件模式已启用", "只读研究", true, []string{tools.Read, tools.Write}, []string{tools.Read, tools.Write}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			section, defs := subagentParentTools(tc.language, views, tc.files, tc.parentTools)
			if !strings.Contains(section.Body, tc.marker) || strings.Contains(section.Body, report) || strings.Contains(section.Body, answer) {
				t.Fatalf("unexpected researcher context for %s", tc.language)
			}
			if tc.files != strings.Contains(section.Body, tc.fileMarker) || tc.files != strings.Contains(section.Body, "finish_reason") {
				t.Fatalf("file guidance presence = %v for %s", tc.files, tc.name)
			}
			for _, view := range views {
				if !strings.Contains(section.Body, view.Status+" ("+view.ID+")") {
					t.Errorf("guidance in %s omitted the status for %s", tc.language, view.ID)
				}
			}
			for _, def := range defs {
				if !strings.Contains(section.Body, def.Name) {
					t.Errorf("guidance in %s omitted %s", tc.language, def.Name)
				}
			}
			spawn := slices.IndexFunc(defs, func(def provider.ToolDef) bool { return def.Name == subagentSpawnTool })
			if spawn < 0 {
				t.Fatal("parent tools lack agent_spawn")
			}
			if got := strings.Contains(section.Body, tc.readOnlyMarker); got != !tc.files {
				t.Errorf("read-only guidance present = %v, want %v", got, !tc.files)
			}
			if got := strings.Contains(defs[spawn].Description, tc.readOnlyMarker); got != !tc.files {
				t.Errorf("read-only spawn description present = %v, want %v", got, !tc.files)
			}
			properties, _ := defs[spawn].Schema["properties"].(map[string]any)
			toolsProperty, hasTools := properties["tools"]
			if !tc.files {
				if hasTools {
					t.Fatalf("read-only agent_spawn exposes tools: %+v", toolsProperty)
				}
				return
			}
			property, _ := toolsProperty.(map[string]any)
			items, _ := property["items"].(map[string]any)
			enum, _ := items["enum"].([]string)
			if !slices.Equal(enum, tc.allowed) {
				t.Fatalf("file-mode tools enum = %v, want %v", enum, tc.allowed)
			}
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
		run.view.Report = "private progress"
		invocation.Arguments["timeout_ms"] = 0.0
		got := controller.wait(t.Context(), invocation, noSteering)
		var pending struct {
			subagentView
			Reason string `json:"pending_reason"`
		}
		if got.IsError || json.Unmarshal([]byte(got.Content[0].Text), &pending) != nil || pending.ID != id || pending.Status != subagentRunning || pending.Reason != "timeout" || pending.Report != "" || ctx.Err() != nil {
			t.Fatalf("expected a pending run without report text: %+v", got)
		}
		delete(invocation.Arguments, "timeout_ms")
		result := make(chan tools.Result, 1)
		go func() { result <- controller.wait(t.Context(), invocation, noSteering) }()
		synctest.Wait()
		if got := controller.stopTool(t.Context(), tools.Invocation{Arguments: map[string]any{"run_id": id}}); got.IsError || ctx.Err() == nil {
			t.Fatalf("stop tool did not cancel a run while a wait was pending: %+v", got)
		}
		controller.settle(run, true, subagentFrame{Status: subagentStatusFailed})
		if got := <-result; got.IsError || !strings.Contains(got.Content[0].Text, subagentStatusCancelled) {
			t.Fatalf("wait did not return the settled cancellation: %+v", got)
		}
	})
}

func TestSubagentWaitAnyAndAll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		controller, _, a := subagentWaitFixture(t)
		controller.enable(subagentParallelLimit)
		_, b := acceptedSubagentFixture(t, controller)
		ids := []string{b.view.ID, a.view.ID}
		anyRun := subagentWaitInvocation(ids...)
		anyRun.Arguments["mode"] = "any"
		allRuns := subagentWaitInvocation(ids...)
		noSteering := func() <-chan struct{} { return nil }
		anyResult, allResult := make(chan tools.Result, 1), make(chan tools.Result, 1)
		go func() { anyResult <- controller.wait(t.Context(), anyRun, noSteering) }()
		go func() { allResult <- controller.wait(t.Context(), allRuns, noSteering) }()
		synctest.Wait()
		assertSubagentWaitPending(t, anyResult)
		assertSubagentWaitPending(t, allResult)

		// Unconfirmed cleanup keeps its slot, but the failure satisfies a wait.
		controller.settle(a, false, subagentFrame{Status: subagentStatusFailed, Text: "private failure detail"})
		assertSubagentWaitStatuses(t, <-anyResult, ids, "", subagentRunning, subagentStatusFailed)
		synctest.Wait()
		assertSubagentWaitPending(t, allResult)
		controller.settle(b, true, subagentFrame{Status: subagentStatusCompleted, Text: "private answer"})
		assertSubagentWaitStatuses(t, <-allResult, ids, "", subagentStatusCompleted, subagentStatusFailed)
		assertSubagentWaitStatuses(t, controller.wait(t.Context(), anyRun, noSteering), ids, "", subagentStatusCompleted, subagentStatusFailed)

		_, unpublished, _, err := controller.reserve(t.Context(), subagentGrantRequest{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(unpublished.cancel)
		invalid := [][]any{
			{a.view.ID, a.view.ID}, {a.view.ID, "unknown"}, {a.view.ID, unpublished.view.ID},
			{a.view.ID, "invalid id"}, {a.view.ID, 5},
		}
		for _, selection := range invalid {
			anyRun.Arguments["run_ids"] = selection
			if got := controller.wait(t.Context(), anyRun, noSteering); !got.IsError {
				t.Fatalf("wait accepted invalid selection %v: %+v", selection, got)
			}
		}
	})
}

func TestSubagentWaitMultipleInterruptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		controller, ctxA, a := subagentWaitFixture(t)
		controller.enable(subagentParallelLimit)
		ctxB, b := acceptedSubagentFixture(t, controller)
		_, unrelated := acceptedSubagentFixture(t, controller)
		ids := []string{a.view.ID, b.view.ID}
		invocation := subagentWaitInvocation(ids...)
		noSteering := func() <-chan struct{} { return nil }
		invocation.Arguments["timeout_ms"] = 0.0
		assertSubagentWaitStatuses(t, controller.wait(t.Context(), invocation, noSteering), ids, "timeout", subagentRunning, subagentRunning)
		invocation.Arguments["timeout_ms"] = 10.0
		result := make(chan tools.Result, 1)
		start := time.Now()
		go func() { result <- controller.wait(t.Context(), invocation, noSteering) }()
		synctest.Wait()
		<-time.After(4 * time.Millisecond)
		controller.settle(unrelated, true, subagentFrame{Status: subagentStatusCompleted})
		synctest.Wait()
		assertSubagentWaitPending(t, result)
		assertSubagentWaitStatuses(t, <-result, ids, "timeout", subagentRunning, subagentRunning)
		if elapsed := time.Since(start); elapsed != 10*time.Millisecond {
			t.Fatalf("unrelated settlement changed the fake deadline: %s", elapsed)
		}

		delete(invocation.Arguments, "timeout_ms")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { result <- controller.wait(ctx, invocation, noSteering) }()
		synctest.Wait()
		cancel()
		assertSubagentWaitStatuses(t, <-result, ids, "interrupted", subagentRunning, subagentRunning)
		const text = "Keep this parent input queued."
		for _, queued := range []bool{true, false} {
			parent := agent.New(nil, nil, nil, nil)
			if queued {
				parent.Steer(text)
			}
			go func() { result <- controller.wait(t.Context(), invocation, parent.SteeringSignal) }()
			if !queued {
				synctest.Wait()
				parent.Steer(text)
			}
			assertSubagentWaitStatuses(t, <-result, ids, "parent steering", subagentRunning, subagentRunning)
			if steering := parent.ClearSteering(); len(steering) != 1 || steering[0] != text {
				t.Fatalf("wait consumed or duplicated steering: %v", steering)
			}
		}
		if ctxA.Err() != nil || ctxB.Err() != nil {
			t.Fatal("interrupting a wait stopped one of the selected workers")
		}
	})
}

func TestSubagentWaitPinsEvictedResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		controller, _, a := subagentWaitFixture(t)
		controller.enable(subagentParallelLimit)
		controller.settle(a, true, subagentFrame{Status: subagentStatusCompleted, Text: "first answer"})
		_, b := acceptedSubagentFixture(t, controller)
		ids := []string{a.view.ID, b.view.ID}
		invocation := subagentWaitInvocation(ids...)
		noSteering := func() <-chan struct{} { return nil }
		result := make(chan tools.Result, 1)
		go func() { result <- controller.wait(t.Context(), invocation, noSteering) }()
		synctest.Wait()
		assertSubagentWaitPending(t, result)

		// Exercise the public limit independently of the controller constants.
		var newer, statuses []string
		for range 8 {
			_, run := acceptedSubagentFixture(t, controller)
			newer = append(newer, run.view.ID)
			statuses = append(statuses, subagentStatusCompleted)
			controller.settle(run, true, subagentFrame{Status: subagentStatusCompleted})
		}
		for _, id := range newer {
			if got := controller.inspect(t.Context(), tools.Invocation{Arguments: map[string]any{"run_id": id}}); got.IsError {
				t.Fatalf("recently settled run %s is missing", id)
			}
		}
		snapshot := subagentWaitInvocation(newer...)
		snapshot.Arguments["timeout_ms"] = 0.0
		assertSubagentWaitStatuses(t, controller.wait(t.Context(), snapshot, noSteering), newer, "", statuses...)
		// The first eight satisfy any, but a ninth known ID must still fail.
		nine := subagentWaitInvocation(append(newer, b.view.ID)...)
		nine.Arguments["mode"] = "any"
		if got := controller.wait(t.Context(), nine, noSteering); !got.IsError {
			t.Fatalf("wait accepted nine known IDs: %+v", got)
		}
		if got := controller.wait(t.Context(), subagentWaitInvocation(a.view.ID), noSteering); !got.IsError {
			t.Fatalf("new wait accepted an evicted ID: %+v", got)
		}
		synctest.Wait()
		assertSubagentWaitPending(t, result)
		controller.settle(b, true, subagentFrame{Status: subagentStatusFailed})
		assertSubagentWaitStatuses(t, <-result, ids, "", subagentStatusCompleted, subagentStatusFailed)
	})
}

func assertSubagentWaitPending(t *testing.T, result <-chan tools.Result) {
	t.Helper()
	select {
	case got := <-result:
		t.Fatalf("wait returned before its condition was satisfied: %+v", got)
	default:
	}
}

func assertSubagentWaitStatuses(t *testing.T, result tools.Result, ids []string, reason string, statuses ...string) {
	t.Helper()
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("wait returned an error or invalid content: %+v", result)
	}
	var got struct {
		Runs []struct {
			ID     string `json:"run_id"`
			Status string `json:"status"`
		} `json:"runs"`
		Reason *string `json:"pending_reason"`
	}
	decoder := json.NewDecoder(strings.NewReader(result.Content[0].Text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&got); err != nil || len(got.Runs) != len(ids) {
		t.Fatalf("invalid multi-run wait result: %s (%v)", result.Content[0].Text, err)
	}
	if (reason == "" && got.Reason != nil) || (reason != "" && (got.Reason == nil || *got.Reason != reason)) {
		t.Fatalf("want pending reason %q: %s", reason, result.Content[0].Text)
	}
	for i, id := range ids {
		if got.Runs[i].ID != id || got.Runs[i].Status != statuses[i] {
			t.Fatalf("want %s (%s) at position %d: %s", id, statuses[i], i, result.Content[0].Text)
		}
	}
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
	controller.enable(1)
	if controller.available() {
		t.Fatal("researcher tools advertised without parent read")
	}
	if _, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{}); err == nil {
		run.cancel()
		t.Fatal("researcher was admitted without parent read")
	}

	t.Run("write outside parent tools rejected", func(t *testing.T) {
		controller := newSubagentToolController("read", "edit")
		change, ok := controller.enableFiles(1)
		if !ok || !slices.Equal(change.allowed, []string{"read", "edit"}) || !controller.available() {
			t.Fatalf("parent read and edit did not enable file mode: %+v", change)
		}
		if _, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{present: true, tools: []string{"write"}}); err == nil {
			run.cancel()
			t.Fatal("write beyond the parent tool set was reserved")
		} else if !strings.Contains(err.Error(), "not available to the parent") {
			t.Fatalf("wrong permission refusal: %v", err)
		}
		ctx, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{present: true, tools: []string{"edit"}})
		if err != nil {
			t.Fatalf("valid file call did not reserve the free slot: %v", err)
		}
		if !slices.Equal(run.view.Tools, []string{"edit"}) {
			t.Fatalf("reserved grant = %v", run.view.Tools)
		}
		if _, another, _, err := controller.reserve(t.Context(), subagentGrantRequest{}); err == nil {
			another.cancel()
			t.Fatal("permission refusal consumed the slot")
		}
		controller.settle(run, true, subagentFrame{Status: subagentStatusFailed})
		if ctx.Err() == nil {
			t.Fatal("settling did not cancel the reservation context")
		}
	})

	t.Run("read only refuses file mode without changing it", func(t *testing.T) {
		controller := newSubagentToolController("read")
		if change, ok := controller.enableFiles(1); ok || len(change.allowed) != 0 {
			t.Fatalf("file mode enabled without a mutation tool: %+v", change)
		}
		if views, limit, files := controller.snapshot(); limit != 0 || files || len(views) != 0 {
			t.Fatalf("refused file enablement changed mode: limit=%d files=%v views=%d", limit, files, len(views))
		}
		controller.enable(1)
		if change, ok := controller.enableFiles(subagentParallelLimit); ok || len(change.allowed) != 0 {
			t.Fatalf("parallel file mode enabled without a mutation tool: %+v", change)
		}
		if _, limit, files := controller.snapshot(); limit != 1 || files {
			t.Fatalf("refused file enablement changed the existing mode: limit=%d files=%v", limit, files)
		}
		if _, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{present: true, tools: []string{"edit"}}); err == nil {
			run.cancel()
			t.Fatal("read-only controller reserved file tools")
		}
	})

	t.Run("malformed spawn tools leave the slot free", func(t *testing.T) {
		controller := newSubagentToolController("read", "edit", "write")
		if _, ok := controller.enableFiles(1); !ok {
			t.Fatal("file mode did not enable")
		}
		for _, tc := range []struct {
			name string
			args map[string]any
		}{
			{"null tools", map[string]any{"task": "task marker", "tools": nil}},
			{"wrong tools type", map[string]any{"task": "task marker", "tools": "read"}},
			{"null tool item", map[string]any{"task": "task marker", "tools": []any{nil}}},
			{"wrong tool item", map[string]any{"task": "task marker", "tools": []any{"edit", 1}}},
			{"duplicate tools", map[string]any{"task": "task marker", "tools": []any{"read", "read"}}},
			{"unsupported tool", map[string]any{"task": "task marker", "tools": []any{"bash"}}},
			{"settings syntax", map[string]any{"task": "task marker", "tools": []any{"+edit"}}},
			{"extra field", map[string]any{"task": "task marker", "tools": []any{"edit"}, "extra": true}},
			{"extra field without tools", map[string]any{"task": "task marker", "extra": true}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if result := controller.spawn(t.Context(), tools.Invocation{Arguments: tc.args}); !result.IsError {
					t.Fatalf("malformed tools accepted: %+v", result)
				}
			})
		}
		_, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{present: true, tools: []string{"edit"}})
		if err != nil {
			t.Fatalf("rejected spawns consumed the slot: %v", err)
		}
		controller.settle(run, true, subagentFrame{Status: subagentStatusFailed})
	})

	t.Run("tools field rejected in read-only mode", func(t *testing.T) {
		controller := newSubagentToolController("read", "edit", "write")
		controller.enable(1)
		result := controller.spawn(t.Context(), tools.Invocation{Arguments: map[string]any{
			"task": "task marker", "tools": []any{"read"},
		}})
		if !result.IsError || !strings.Contains(result.Content[0].Text, "require file mode") {
			t.Fatalf("read-only tools field was not refused: %+v", result)
		}
		_, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{})
		if err != nil {
			t.Fatalf("refused read-only tools call consumed the slot: %v", err)
		}
		controller.settle(run, true, subagentFrame{Status: subagentStatusFailed})
	})
}

func newSubagentToolController(toolNames ...string) *subagentController {
	live := newLiveConfig()
	live.publish(agent.LiveSettings{Provider: subagentBenchmarkProvider{}, Model: provider.ModelMeta{Provider: "fixture"}}, nil, subagentProfile{tools: toolNames})
	return newSubagentController(live)
}

func TestSubagentAccountTransitionAdmission(t *testing.T) {
	controller, ctxA, running := subagentWaitFixture(t)
	controller.enable(subagentParallelLimit)
	controller.live.publish(agent.LiveSettings{Provider: subagentBenchmarkProvider{}, Model: provider.ModelMeta{
		Provider: "fixture-codex-route", API: "openai-codex-responses",
	}}, nil, subagentProfile{tools: []string{"read"}})
	ctxB, codex := acceptedSubagentFixture(t, controller)
	for _, account := range []string{running.account, "openai-codex"} {
		if _, err := controller.beginAccountChange(account, false); err == nil || !strings.Contains(err.Error(), "before changing this account") {
			t.Fatalf("expected an English account refusal for %s during the assignment, got %v", account, err)
		}
	}
	unrelated, err := controller.beginAccountChange("unrelated-fixture", false)
	if err != nil {
		t.Fatal(err)
	}
	if ctxA.Err() != nil || ctxB.Err() != nil {
		t.Fatal("unrelated account change cancelled an assignment")
	}
	unrelated()
	controller.settle(codex, false, subagentFrame{Status: subagentStatusFailed})
	if _, err := controller.beginAccountChange("openai-codex", true); err == nil || err.Error() != "更改此账号前，请停止研究子代理或等待其完成。" {
		t.Fatalf("expected a Chinese account refusal after unconfirmed cleanup, got %v", err)
	}
	if !controller.quitBlocked() {
		t.Fatal("unconfirmed cleanup allowed quit with a live sibling")
	}
	controller.settle(running, true, subagentFrame{Status: subagentStatusCompleted, Text: "result"})
	if controller.quitBlocked() || !controller.occupied() {
		t.Fatal("unconfirmed cleanup did not retain the reservation without blocking quit")
	}
	if _, err := controller.beginSessionChange(); err == nil {
		t.Fatal("session replacement allowed with unconfirmed cleanup")
	}
	r := &runtime{researchers: controller}
	if err := r.cloneSession(func(string) {}); err == nil || !strings.Contains(err.Error(), "before cloning") {
		t.Fatal("clone did not refuse the reserved slot")
	}
	controller.live.publish(agent.LiveSettings{Provider: subagentBenchmarkProvider{}, Model: provider.ModelMeta{Provider: running.account}}, nil, subagentProfile{tools: []string{"read"}})
	change, err := controller.beginAccountChange(running.account, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controller.beginAccountChange("unrelated-fixture", true); err == nil || err.Error() != "请先完成当前账号操作。" {
		t.Fatalf("unexpected Chinese refusal during account change: %v", err)
	}
	if ctx, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{}); err == nil {
		run.cancel()
		t.Fatalf("admitted an assignment during its account transition: %v", ctx.Err())
	}
	change()
	if _, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{}); err != nil {
		t.Fatalf("account change did not release admission: %v", err)
	} else {
		run.cancel()
	}
}

func TestSubagentInteractiveAccountEntryPoints(t *testing.T) {
	const account = "deepseek"
	live := newLiveConfig()
	live.publish(agent.LiveSettings{Provider: subagentBenchmarkProvider{}, Model: provider.ModelMeta{Provider: account}}, nil, subagentProfile{tools: []string{"read"}})
	controller := newSubagentController(live)
	controller.enable(1)
	r := testRuntime(t)
	console := authCommandConsole(t)
	r.lifecycle, r.researchers, r.state = &terminalLifecycle{console: console}, controller, StateIdle
	if err := r.loginCommand(account, console); err != nil {
		t.Fatal(err)
	}
	if _, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{}); err == nil {
		run.cancel()
		t.Fatal("same-account assignment slipped through after login opened")
	}
	r.cancelLogin(console)
	ctx, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{})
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
	if ctx.Err() != nil || controller.view(run.view.ID).Status != subagentRunning {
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
	if correction := controller.view(run.view.ID).Correction; correction == nil || correction.Command != 1 || correction.State != subagentCorrectionApplied {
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
		controller, _, sibling := subagentWaitFixture(t)
		controller.enable(subagentParallelLimit)
		_, run := acceptedSubagentFixture(t, controller)
		link := newSubagentLink(run.view.ID)
		run.link = link
		run.view.Correction = &subagentCorrectionView{Command: 1, State: subagentCorrectionApplied}
		result := make(chan tools.Result, 1)
		go func() { result <- controller.send(t.Context(), run.view.ID, "rejected correction") }()
		// No input pump took the write. Settle first, then fail the handoff.
		synctest.Wait()
		if got := controller.view(run.view.ID).Correction; got == nil || got.Command != 2 || got.State != subagentCorrectionPending {
			t.Fatalf("second correction was not pending at settlement: %+v", got)
		}
		controller.settle(run, true, subagentFrame{Status: subagentStatusCompleted, Text: "answer"})
		controller.settle(sibling, true, subagentFrame{Status: subagentStatusCompleted, Text: "sibling answer"})
		link.finishInput(nil)
		if got := <-result; !got.IsError {
			t.Fatalf("rejected correction appeared delivered: %+v", got)
		}
		if got := controller.view(run.view.ID); got.Answer != "answer" || got.Correction == nil || got.Correction.Command != 1 || got.Correction.State != subagentCorrectionApplied {
			t.Fatalf("retained result did not restore the applied correction: %+v", got)
		}
		if got := controller.view(sibling.view.ID); got.Answer != "sibling answer" || got.Correction != nil {
			t.Fatalf("rejected correction affected a sibling: %+v", got)
		}
	})
}

func TestSubagentCorrectionReplyKeepsOwnCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		controller, _, run := subagentWaitFixture(t)
		id := run.view.ID
		link := newSubagentLink(id)
		run.link = link
		first, second := make(chan tools.Result, 1), make(chan tools.Result, 1)
		go func() { first <- controller.send(t.Context(), id, "first correction") }()
		write := <-link.input
		// The worker can acknowledge the first frame before its sender
		// resumes. A local correction can then overlap the model tool reply.
		for _, state := range []string{subagentCorrectionQueued, subagentCorrectionApplied} {
			if !controller.acknowledgeCorrection(run, subagentCorrectionAck{ID: id, Command: 1, State: state}) {
				t.Fatal("first correction acknowledgement rejected")
			}
		}
		go func() { second <- controller.send(t.Context(), id, "second correction") }()
		synctest.Wait()
		close(write.done)
		got := <-first
		close((<-link.input).done)
		if next := <-second; next.IsError || controller.view(id).Correction.Command != 2 {
			t.Fatalf("second correction lost: %+v", next)
		}
		var reply subagentView
		if got.IsError || json.Unmarshal([]byte(got.Content[0].Text), &reply) != nil || reply.ID != id || reply.Correction == nil || reply.Correction.Command != 1 || reply.Correction.State != subagentCorrectionApplied {
			t.Fatalf("wrong receipt for the first correction: %+v", got)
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
	controller.settle(run, true, subagentFrame{Status: subagentStatusFailed})
	if view := controller.view(run.view.ID); view.Correction.State != subagentCorrectionUnknown {
		t.Fatalf("failed run falsely confirmed the correction: %+v", view.Correction)
	}
}

func subagentWaitFixture(t *testing.T) (*subagentController, context.Context, *subagentRun) {
	t.Helper()
	live := newLiveConfig()
	live.publish(agent.LiveSettings{Provider: subagentBenchmarkProvider{}, Model: provider.ModelMeta{Provider: "fixture"}}, nil, subagentProfile{tools: []string{"read"}})
	controller := newSubagentController(live)
	controller.enable(1)
	ctx, run := acceptedSubagentFixture(t, controller)
	return controller, ctx, run
}

func acceptedSubagentFixture(t *testing.T, controller *subagentController) (context.Context, *subagentRun) {
	t.Helper()
	ctx, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(run.cancel)
	if !controller.accept(ctx, t.Context(), run) {
		t.Fatal("could not publish the wait test assignment")
	}
	return ctx, run
}

func subagentWaitInvocation(ids ...string) tools.Invocation {
	runIDs := make([]any, len(ids))
	for i, id := range ids {
		runIDs[i] = id
	}
	return tools.Invocation{Arguments: map[string]any{"run_ids": runIDs, "mode": "all"}}
}
