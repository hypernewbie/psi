package loop

import (
	"slices"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/session"
)

func newTestController(t *testing.T) (*session.Store, *Controller) {
	t.Helper()
	store, err := session.New(session.OpenOptions{Cwd: t.TempDir(), AgentDir: t.TempDir(), SessionDir: t.TempDir(), Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	return store, NewController(store)
}

func TestParseLoopModesAndCounts(t *testing.T) {
	goal, err := Parse("goal finish the migration")
	if err != nil || !goal.Active || goal.Forever || goal.MaxSteps != 0 || goal.Goal != "finish the migration" {
		t.Fatalf("goal = %+v, err=%v", goal, err)
	}
	forever, err := Parse("forever keep checking tests")
	if err != nil || !forever.Active || !forever.Forever || forever.MaxSteps != 0 || forever.Goal != "keep checking tests" {
		t.Fatalf("forever = %+v, err=%v", forever, err)
	}
	counted, err := Parse("3 improve the result")
	if err != nil || !counted.Active || counted.Forever || counted.MaxSteps != 3 || counted.Goal != "improve the result" {
		t.Fatalf("count = %+v, err=%v", counted, err)
	}
	for _, input := range []string{"", "goal", "forever", "0 task", "3abc task", "-2 task", "3", "unknown task"} {
		if _, err := Parse(input); err == nil {
			t.Errorf("Parse(%q) accepted invalid input", input)
		}
	}
}

func TestListLoopSyntax(t *testing.T) {
	state, err := Parse(`[ 001 , " timeouts, [retries] ", "escaped\" and \π", path\name, {}, 001] Compare {} to {}.`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"001", " timeouts, [retries] ", `escaped" and π`, `path\name`, "{}", "001"}
	if !slices.Equal(state.list.items, want) {
		t.Fatalf("items = %q, want %q", state.list.items, want)
	}
	state.CurrentStep = 4
	if got := state.listTask(); got != "Compare {} to {}." {
		t.Fatalf("literal placeholder item expanded a second time: %q", got)
	}
	for _, mode := range []string{"goal", "003", "forever"} {
		state, err := Parse(mode + " \t first  words\n\tsecond line  ")
		if err != nil || state.Goal != "first  words\n\tsecond line" {
			t.Fatalf("legacy prompt for %s = %q, err=%v", mode, state.Goal, err)
		}
	}
}

func TestListLoopLanguageAtSettlement(t *testing.T) {
	store, controller := newTestController(t)
	state, err := controller.Start("[alpha,beta] Review {}")
	if err != nil {
		t.Fatal(err)
	}
	defs := ToolDefinitions(state, "zh")
	if len(defs) != 2 || defs[0].Name != NextToolName || defs[1].Name != PauseToolName || !strings.Contains(defs[1].Description, "澄清") {
		t.Fatalf("list controls: %+v", defs)
	}
	for _, tc := range []struct {
		language string
		stop     bool
		want     string
	}{
		{"zh", false, "第 2 项，共 2 项\n任务：Review beta"},
		{"en", true, "Loop complete — all 2 items done."},
	} {
		response := ListResponse{Language: tc.language, Calls: 1, Control: NextToolName}
		stop, err := controller.SettleList(t.Context(), controller.Snapshot().ListTurn(), response)
		if err != nil || stop != tc.stop {
			t.Fatalf("%s: stop=%v, err=%v", tc.language, stop, err)
		}
		path, err := store.ActivePath()
		if err != nil || len(path) == 0 {
			t.Fatalf("active path: length=%d, err=%v", len(path), err)
		}
		message := path[len(path)-1].CustomMessage
		if message == nil || !strings.Contains(message.Content.(string), tc.want) {
			t.Fatalf("%s: saved message = %+v", tc.language, message)
		}
	}
}

func TestListLoopExpansionLimitAndRejectedStart(t *testing.T) {
	store, controller := newTestController(t)
	before := store.EntryCount()
	atLimit := strings.Repeat("π", maxListTaskBytes/len("π")/2)
	state, err := Parse("[" + atLimit + "] {}{}")
	if err != nil || len(state.listTask()) != maxListTaskBytes {
		t.Fatalf("exact byte limit rejected: %v", err)
	}
	for _, input := range []string{
		"[] {}", "[a,,b] {}", "[a,] {}", "[[a],b] {}", `[" "] {}`, `["a" "b"] {}`,
		`[a "b"] {}`, `["a"junk] {}`, `["a] {}`, `["a\`, `[a {}]`, `[a]x{}`, `[a]`,
		"[" + atLimit + "x] {}{}", "[x] {}" + strings.Repeat("x", maxListTaskBytes+1),
	} {
		if _, err := controller.Start(input); err == nil || !strings.Contains(err.Error(), "byte") {
			t.Errorf("invalid input of length %d: expected error with a position, got %v", len(input), err)
		}
	}
	if store.EntryCount() != before || controller.Snapshot() != EmptyState() {
		t.Fatal("rejected list changed the store or controller")
	}
}

// A claim never closes the loop; only a confirmed verdict does.
func TestLoopDoneClaimsAndApproveConfirms(t *testing.T) {
	_, controller := newTestController(t)
	if _, err := controller.Start("goal complete the task"); err != nil {
		t.Fatal(err)
	}
	claim := controller.HandleDone(map[string]any{"reason": "all checks pass"}, "en")
	if claim.Error || !claim.State.Active || !claim.State.Evaluating || claim.State.ClaimReason != "all checks pass" {
		t.Fatalf("claim result = %+v", claim)
	}
	if !strings.Contains(claim.Text, "Claim recorded") {
		t.Fatalf("claim text = %q", claim.Text)
	}
	stale := controller.HandleDone(map[string]any{"reason": "second claim"}, "en")
	if !stale.Error || !strings.Contains(stale.Text, "already being checked") {
		t.Fatalf("stale claim = %+v", stale)
	}
	rejected := controller.HandleApprove(map[string]any{"verdict": "not_reached", "reason": "tests fail"}, "en")
	if rejected.Error || !rejected.State.Active || rejected.State.Evaluating {
		t.Fatalf("rejected verdict = %+v", rejected)
	}
	if !strings.Contains(rejected.Text, "loop stays open") {
		t.Fatalf("rejected text = %q", rejected.Text)
	}
	if result := controller.HandleDone(map[string]any{"reason": "fixed the tests"}, "en"); result.Error || !result.State.Evaluating {
		t.Fatalf("second claim = %+v", result)
	}
	approved := controller.HandleApprove(map[string]any{"verdict": "reached", "reason": "tests and lint pass"}, "en")
	if approved.Error || approved.State.Active || !approved.State.Done || approved.State.Evaluating {
		t.Fatalf("approved verdict = %+v", approved)
	}
	if approved.State.ReasonDone != "tests and lint pass" {
		t.Fatalf("reason done = %q", approved.State.ReasonDone)
	}
	if !strings.Contains(approved.Text, "Loop complete after 1 iteration(s)") {
		t.Fatalf("approved text = %q", approved.Text)
	}
}

func TestLoopDoneRequiresReasonAndApproveRequiresClaim(t *testing.T) {
	_, controller := newTestController(t)
	if _, err := controller.Start("goal write docs"); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{{}, {"reason": "   "}, {"summary": "legacy"}, {"status": "next", "summary": "legacy next"}} {
		result := controller.HandleDone(args, "en")
		if !result.Error || result.State.Evaluating || !strings.Contains(result.Text, "needs a reason") {
			t.Fatalf("HandleDone(%v) = %+v", args, result)
		}
	}
	result := controller.HandleApprove(map[string]any{"verdict": "reached", "reason": "done"}, "en")
	if !result.Error || !strings.Contains(result.Text, "only available") {
		t.Fatalf("verdict without claim = %+v", result)
	}
	if state := controller.Snapshot(); !state.Active || state.Done || state.Evaluating {
		t.Fatalf("state after rejected calls = %+v", state)
	}
	// A legacy { status: "done", summary } claim folds into the current shape.
	legacy := controller.HandleDone(map[string]any{"status": "done", "summary": "legacy done"}, "en")
	if legacy.Error || !legacy.State.Evaluating || legacy.State.ClaimReason != "legacy done" {
		t.Fatalf("legacy done claim = %+v", legacy)
	}
}

// The turn boundary advances the loop; the model cannot advance it.
func TestTurnEndAdvancesLoopAndCheckResumes(t *testing.T) {
	_, controller := newTestController(t)
	if _, err := controller.Start("goal iterate"); err != nil {
		t.Fatal(err)
	}
	for want := 1; want <= 2; want++ {
		messageType, prompt, ok, err := controller.ContinuePrompt("en")
		if err != nil || !ok || messageType != IterationMessageType {
			t.Fatalf("continue = %q %v", messageType, ok)
		}
		state := controller.Snapshot()
		if state.CurrentStep != want || !strings.Contains(prompt, "Iteration "+string(rune('0'+want+1))) {
			t.Fatalf("advance %d state = %+v prompt = %q", want, state, prompt)
		}
	}
	if result := controller.HandleDone(map[string]any{"reason": "looks done"}, "en"); result.Error {
		t.Fatal(result.Text)
	}
	messageType, prompt, ok, err := controller.ContinuePrompt("en")
	if err != nil || !ok || messageType != ResumeMessageType {
		t.Fatalf("check-turn continue = %q %v", messageType, ok)
	}
	state := controller.Snapshot()
	if !state.Active || state.Evaluating || state.CurrentStep != 2 {
		t.Fatalf("resume state = %+v", state)
	}
	if !strings.Contains(prompt, "not confirmed") || !strings.Contains(prompt, "looks done") {
		t.Fatalf("resume prompt = %q", prompt)
	}
	if _, _, ok, err := controller.ContinuePrompt("en"); err != nil || !ok {
		t.Fatalf("resumed loop stopped advancing: %v", err)
	}
}

func TestEvaluationAndResumePromptsFollowClaim(t *testing.T) {
	_, controller := newTestController(t)
	if _, err := controller.Start("goal verify"); err != nil {
		t.Fatal(err)
	}
	if _, ok := controller.EvaluationPrompt("zh"); ok {
		t.Fatal("evaluation prompt appeared without a claim")
	}
	claim := controller.HandleDone(map[string]any{"reason": "seems done"}, "zh")
	if claim.Error || !strings.Contains(claim.Text, "已记录声明") {
		t.Fatalf("claim = %+v", claim)
	}
	prompt, ok := controller.EvaluationPrompt("zh")
	if !ok || !strings.Contains(prompt, "验证完成情况") || !strings.Contains(prompt, "seems done") || !strings.Contains(prompt, `verdict 设为 "not_reached"`) {
		t.Fatalf("evaluation prompt = %q %v", prompt, ok)
	}
	if _, ok := controller.ResumePrompt("", "zh"); ok {
		t.Fatal("resume prompt appeared during a pending check")
	}
	controller.HandleApprove(map[string]any{"verdict": "not_reached", "reason": "missing tests"}, "zh")
	resume, ok := controller.ResumePrompt("missing tests", "zh")
	if !ok || !strings.Contains(resume, "循环仍在运行：missing tests") {
		t.Fatalf("resume prompt = %q %v", resume, ok)
	}
}

func TestForeverLoopHasNoToolAndCannotBeControlled(t *testing.T) {
	_, controller := newTestController(t)
	state, err := controller.Start("forever keep testing")
	if err != nil {
		t.Fatal(err)
	}
	if defs := ToolDefinitions(state, "en"); len(defs) != 0 {
		t.Fatalf("forever loop exposed loop tools: %+v", defs)
	}
	addition := SystemPromptAddition(state, "en")
	for _, tool := range []string{"loop_done", "loop_approve"} {
		if strings.Contains(addition, tool) {
			t.Fatalf("forever system prompt exposed %s: %q", tool, addition)
		}
	}
	for _, result := range []ControlResult{
		controller.HandleDone(map[string]any{"reason": "stale"}, "en"),
		controller.HandleApprove(map[string]any{"verdict": "reached"}, "en"),
	} {
		if !result.Error || !result.State.Active || !strings.Contains(result.Text, "unavailable") {
			t.Fatalf("forever tool call = %+v", result)
		}
	}
	messageType, prompt, ok, err := controller.ContinuePrompt("en")
	if err != nil || !ok || messageType != NudgeMessageType || !strings.Contains(prompt, "Only the user can stop") {
		t.Fatalf("forever continuation = %q %q %v", messageType, prompt, ok)
	}
}

func TestBuildPromptAndNudgePromptAllModes(t *testing.T) {
	foreverState := State{Active: true, Forever: true, Goal: "run test suite"}
	bp := BuildPrompt(foreverState, "en")
	if !strings.Contains(bp, "Forever Loop") || !strings.Contains(bp, "run test suite") {
		t.Errorf("BuildPrompt forever = %q", bp)
	}
	if np := NudgePrompt(foreverState, "en"); !strings.Contains(np, "The forever loop remains active") {
		t.Errorf("NudgePrompt forever = %q", np)
	}

	countState := State{Active: true, CurrentStep: 1, MaxSteps: 3, Goal: "polish"}
	if bp := BuildPrompt(countState, "en"); !strings.Contains(bp, "Pass 2 of 3") || !strings.Contains(bp, "refinement pass") {
		t.Errorf("BuildPrompt count = %q", bp)
	}
	if np := NudgePrompt(countState, "en"); !strings.Contains(np, "pass 2/3") {
		t.Errorf("NudgePrompt count = %q", np)
	}

	goalState := State{Active: true, CurrentStep: 1, Goal: "fix bugs"}
	bp = BuildPrompt(goalState, "en")
	if !strings.Contains(bp, "Iteration 2") || !strings.Contains(bp, "fix bugs") || !strings.Contains(bp, "loop_done") {
		t.Errorf("BuildPrompt goal = %q", bp)
	}
	if strings.Contains(bp, "loop_control") {
		t.Errorf("BuildPrompt goal still names loop_control: %q", bp)
	}
}

func TestSystemPromptAdditionAndToolDefinition(t *testing.T) {
	if got := SystemPromptAddition(State{Active: false}, "en"); got != "" {
		t.Errorf("SystemPromptAddition(inactive) = %q, want empty", got)
	}
	forever := State{Active: true, Forever: true, Goal: "monitor"}
	if got := SystemPromptAddition(forever, "en"); !strings.Contains(got, "Active Forever Loop") {
		t.Errorf("SystemPromptAddition(forever) = %q", got)
	}

	working := State{Active: true, CurrentStep: 0, Goal: "ship feature"}
	gotWorking := SystemPromptAddition(working, "en")
	if !strings.Contains(gotWorking, "Iteration: 1") || !strings.Contains(gotWorking, "loop_done") {
		t.Errorf("SystemPromptAddition(working) = %q", gotWorking)
	}
	if strings.Contains(gotWorking, "loop_next") {
		t.Errorf("goal loop advertises loop_next: %q", gotWorking)
	}
	workingDefs := ToolDefinitions(working, "en")
	if len(workingDefs) != 1 || workingDefs[0].Name != DoneToolName {
		t.Fatalf("goal working tool definitions = %+v", workingDefs)
	}
	done := workingDefs[0]
	if done.Schema == nil {
		t.Fatalf("loop_done schema missing: %+v", done)
	}
	if required, _ := done.Schema["required"].([]string); len(required) != 1 || required[0] != "reason" {
		t.Errorf("loop_done required = %#v", done.Schema["required"])
	}
	countDefs := ToolDefinitions(State{Active: true, MaxSteps: 3, Goal: "ship feature"}, "en")
	if len(countDefs) != 2 || countDefs[0].Name != NextToolName || countDefs[1].Name != DoneToolName {
		t.Fatalf("count working tool definitions = %+v", countDefs)
	}
	if next := countDefs[0]; next.Schema == nil || next.Schema["required"] != nil {
		t.Errorf("loop_next schema = %+v", next.Schema)
	}

	checking := State{Active: true, CurrentStep: 2, Goal: "ship feature", Evaluating: true, ClaimReason: "shipped"}
	gotChecking := SystemPromptAddition(checking, "en")
	if !strings.Contains(gotChecking, "Confirmation check") || !strings.Contains(gotChecking, "loop_approve") {
		t.Errorf("SystemPromptAddition(checking) = %q", gotChecking)
	}
	checkingDefs := ToolDefinitions(checking, "en")
	if len(checkingDefs) != 1 || checkingDefs[0].Name != ApproveToolName {
		t.Fatalf("checking tool definitions = %+v", checkingDefs)
	}
	approve := checkingDefs[0]
	if required, _ := approve.Schema["required"].([]string); len(required) != 2 {
		t.Errorf("loop_approve required = %#v", approve.Schema["required"])
	}

	if defs := ToolDefinitions(State{Active: false, Goal: "x"}, "en"); len(defs) != 0 {
		t.Errorf("inactive loop exposed tools: %+v", defs)
	}
}

func TestLoopStateReconstructsFromActiveSessionBranch(t *testing.T) {
	store, controller := newTestController(t)
	if _, err := controller.Start("goal persist state"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := controller.ContinuePrompt("en"); err != nil || !ok {
		t.Fatalf("turn end did not advance: %v", err)
	}
	controller.HandleDone(map[string]any{"reason": "persisted claim"}, "en")

	restored := NewController(store)
	if err := restored.Reconstruct(); err != nil {
		t.Fatal(err)
	}
	state := restored.Snapshot()
	if !state.Active || state.CurrentStep != 1 || state.Goal != "persist state" || state.Evaluating || state.ClaimReason != "" {
		t.Fatalf("restored state = %+v; pending claim should be discarded", state)
	}
	if _, stopped, err := restored.Stop("user stop"); err != nil || !stopped {
		t.Fatalf("stop returned stopped=%v err=%v", stopped, err)
	}
	restored = NewController(store)
	if err := restored.Reconstruct(); err != nil {
		t.Fatal(err)
	}
	if state := restored.Snapshot(); state.Active || !state.Done || state.ReasonDone != "user stop" || state.Evaluating {
		t.Fatalf("restored stopped state = %+v", state)
	}
}

func TestStatusLineAndSetStore(t *testing.T) {
	store1, controller := newTestController(t)
	if s := controller.StatusLine(); s != "" {
		t.Errorf("StatusLine(inactive) = %q, want empty", s)
	}
	if _, err := controller.Start("goal write tests"); err != nil {
		t.Fatal(err)
	}
	if status := controller.StatusLine(); !strings.Contains(status, "iter 1") || !strings.Contains(status, "write tests") {
		t.Errorf("StatusLine(goal) = %q", status)
	}
	controller.HandleDone(map[string]any{"reason": "claim"}, "en")
	if status := controller.StatusLine(); !strings.Contains(status, "evaluating") {
		t.Errorf("StatusLine(checking) = %q", status)
	}

	store2, err := session.New(session.OpenOptions{Cwd: t.TempDir(), AgentDir: t.TempDir(), SessionDir: t.TempDir(), Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := controller.SetStore(store2); err != nil {
		t.Fatal(err)
	}
	if s := controller.StatusLine(); s != "" {
		t.Errorf("StatusLine after SetStore to empty = %q, want empty", s)
	}
	if err := controller.SetStore(store1); err != nil {
		t.Fatal(err)
	}
	if s := controller.StatusLine(); !strings.Contains(s, "iter 1") {
		t.Errorf("StatusLine after SetStore back = %q, want working iteration", s)
	}
}

func TestControllerConcurrentUsage(t *testing.T) {
	_, controller := newTestController(t)
	if _, err := controller.Start("goal stress test"); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 50; j++ {
				_ = controller.Snapshot()
				_ = controller.StatusLine()
				_, _ = controller.EvaluationPrompt("en")
				_, _ = controller.ResumePrompt("", "en")
			}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}

func FuzzParseLoop(f *testing.F) {
	seeds := []string{
		"goal finish migration",
		"forever run watcher",
		"3 polish app",
		"goal",
		"forever",
		"",
		"-5 negative",
		"0 zero",
		"abc def",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		st, err := Parse(input)
		if err == nil && !validState(st) {
			t.Fatalf("Parse accepted invalid state: %+v for input %q", st, input)
		}
	})
}
