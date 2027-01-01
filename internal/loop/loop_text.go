package loop

import (
	"fmt"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/i18n"
)

var loopCatalog = i18n.Catalog{
	"complete.items": {English: "Loop complete — all %d items done.", Chinese: "循环完成：已完成全部 %d 项。"},
	"list.prompt": {
		English: "## Loop — Item %d of %d\nTask: %s\nWhen this item is complete, call loop_next by itself. If you need clarification, call loop_pause by itself and state what you need. An ordinary reply does not advance the list.",
		Chinese: "## 循环 — 第 %d 项，共 %d 项\n任务：%s\n完成当前项后，单独调用 loop_next。如需澄清，请单独调用 loop_pause 并说明需要哪些信息。普通回复不会推进列表。",
	},
	"list.safety-stop": {
		English: "List loop stopped after %d replies. Item %d of %d is unfinished; %d unstarted. Start a new /loop to run a list again.",
		Chinese: "列表循环在收到 %d 次回复后停止。第 %d 项（共 %d 项）尚未完成，还有 %d 项未开始。要再次运行列表，请启动新的 /loop。",
	},
	"list.next":                {English: "Finish the current list item. Call this tool alone, only after completing the item. An ordinary reply does not advance the list.", Chinese: "结束列表当前项。仅在完成当前项后单独调用此工具。普通回复不会推进列表。"},
	"list.pause":               {English: "Pause the current list item for clarification. Call this tool alone with the question the user needs to answer.", Chinese: "暂停当前项以请求澄清。单独调用此工具，并提出需要用户回答的问题。"},
	"list.reason":              {English: "What you need the user to clarify", Chinese: "需要用户澄清的内容"},
	"list.nudge":               {English: "The current list item is still active.\nTask: %s", Chinese: "当前列表项仍在进行中。\n任务：%s"},
	"list.no-done":             {English: "loop_done is unavailable during a list loop.", Chinese: "列表循环中不能使用 loop_done。"},
	"list.no-approve":          {English: "loop_approve is unavailable during a list loop.", Chinese: "列表循环中不能使用 loop_approve。"},
	"list.batch":               {English: "List controls must settle as a batch.", Chinese: "列表控制调用必须按批次统一处理。"},
	"complete.passes":          {English: "✓ Loop complete — all %d passes done.", Chinese: "✓ 循环完成：已执行全部 %d 个回合。"},
	"complete.iterations":      {English: "✓ Loop complete after %d iteration(s). Reason: %s", Chinese: "✓ 循环在第 %d 轮后完成。原因：%s"},
	"pass.first":               {English: "This is the first pass. Do an initial implementation/analysis.", Chinese: "这是第一回合。执行初步实现或分析。"},
	"pass.refine":              {English: "This is a refinement pass. Review and improve on the previous pass.", Chinese: "这是改进回合。复查并改进前一回合的结果。"},
	"pass.final":               {English: "This is the **final pass**. Do a final polish.", Chinese: "这是**最后一回合**。完成最后的完善工作。"},
	"pass.header":              {English: "## Loop — Pass %d of %d", Chinese: "## 循环 — 第 %d 回合，共 %d 回合"},
	"pass.end":                 {English: "A pass ends when you call loop_next or when you end your turn.", Chinese: "调用 loop_next 或结束你的轮次时，本回合结束。"},
	"pass.done":                {English: "If the goal is fully met earlier, call loop_done and give the reason why.", Chinese: "如果提前完全达到目标，请调用 loop_done 并说明原因。"},
	"task":                     {English: "Task: %s", Chinese: "任务：%s"},
	"goal":                     {English: "Goal: %s", Chinese: "目标：%s"},
	"forever.header":           {English: "## Forever Loop", Chinese: "## 持续循环"},
	"forever.active":           {English: "This work session remains active until the user stops it.", Chinese: "此任务持续运行，直到用户停止。"},
	"forever.work":             {English: "Continue working on the task. Use the available tools when they help.", Chinese: "继续处理任务，按需使用可用工具。"},
	"iteration.header":         {English: "## Loop — Iteration %d", Chinese: "## 循环 — 第 %d 轮"},
	"iteration.work":           {English: "Work toward the goal.", Chinese: "继续完成目标。"},
	"iteration.end":            {English: "Each iteration ends when you end your turn — the loop continues automatically.", Chinese: "你的轮次结束时，本轮循环结束，循环会自动继续。"},
	"iteration.done":           {English: "When the goal is fully met, call loop_done and give the reason why.", Chinese: "完全达到目标后，请调用 loop_done 并说明原因。"},
	"check.header":             {English: "## Loop — Confirmation check", Chinese: "## 循环 — 验证完成情况"},
	"check.claim":              {English: "A claim was made that the goal is met: %s", Chinese: "有一项声明认为目标已达到：%s"},
	"check.judge":              {English: "Has the goal actually been reached? Judge it against the goal itself, not against the claim.", Chinese: "目标真的达到了吗？请按目标本身判断，不要以声明为依据。"},
	"check.yes":                {English: `- Call loop_approve with verdict "reached" and your reason if the goal is genuinely done.`, Chinese: `- 确实达到目标时调用 loop_approve，将 verdict 设为 "reached"，并给出理由。`},
	"check.no":                 {English: `- Call loop_approve with verdict "not_reached" and what is still missing if it is not.`, Chinese: `- 尚未达到时调用 loop_approve，将 verdict 设为 "not_reached"，并说明仍缺少什么。`},
	"resume.header":            {English: "## Loop — Iteration %d (not confirmed)", Chinese: "## 循环 — 第 %d 轮（未经确认）"},
	"resume.reason":            {English: "The loop is still open: %s", Chinese: "循环仍在运行：%s"},
	"resume.claim":             {English: "The claim was: %s", Chinese: "原声明为：%s"},
	"resume.work":              {English: "Keep working on the goal. If part of it looks unreachable, do what is achievable and keep going — the loop only closes when a claim is confirmed.", Chinese: "继续完成目标。如果某些部分看来无法完成，先完成可实现的部分并继续。只有在完成声明获得确认后，循环才会关闭。"},
	"resume.unconfirmed-claim": {English: "the claim was not confirmed", Chinese: "未确认完成声明"},
	"resume.unconfirmed-goal":  {English: "the goal was not confirmed", Chinese: "未确认达到目标"},
	"nudge.forever":            {English: "The forever loop remains active.", Chinese: "持续循环仍在运行。"},
	"nudge.continue":           {English: "Continue working on: %s", Chinese: "继续处理：%s"},
	"nudge.stop":               {English: "Only the user can stop this work session.", Chinese: "只有用户可以停止此任务。"},
	"nudge.iteration":          {English: "iteration %d", Chinese: "第 %d 轮"},
	"nudge.pass":               {English: "pass %d/%d", Chinese: "第 %d/%d 回合"},
	"nudge.active":             {English: "The loop is still active — %s.", Chinese: "循环仍在运行 — %s。"},
	"active.header":            {English: "## Active Loop", Chinese: "## 活动循环"},
	"active.forever.header":    {English: "## Active Forever Loop", Chinese: "## 活动的持续循环"},
	"active.forever.work":      {English: "Continue working until the user stops this work session.", Chinese: "继续执行任务，直到用户停止。"},
	"active.check.header":      {English: "## Active Loop — Confirmation check", Chinese: "## 活动循环 — 验证完成情况"},
	"active.check.work":        {English: "A completion claim is being checked. Call `loop_approve` with your verdict.", Chinese: "正在验证完成声明。请调用 `loop_approve` 给出判断。"},
	"active.pass":              {English: "Pass: %d/%d", Chinese: "回合：%d/%d"},
	"active.next":              {English: "Call `loop_next` when this pass is complete.", Chinese: "此回合完成后调用 `loop_next`。"},
	"active.done": {
		English: "Call `loop_done` only when the goal is fully met — a claim is confirmed in a follow-up check before the loop closes.",
		Chinese: "只有完全达到目标时才可调用 `loop_done`。须经后续验证确认声明后，循环才会关闭。",
	},
	"active.iteration": {English: "Iteration: %d", Chinese: "轮次：%d"},
	"active.end":       {English: "The loop advances automatically when you end your turn.", Chinese: "你的轮次结束时，循环会自动推进。"},
	"tool.next": {
		English: "End this iteration and start the next one. " +
			"An iteration also ends when you end your turn, so this is only needed to move on without ending the turn. " +
			"summary: what was accomplished in this iteration (optional).",
		Chinese: "结束本轮循环并进入下一轮。你的轮次结束时也会结束本轮循环；只有想在不结束自己的轮次时进入下一轮才需调用。summary：本轮完成的工作（可选）。",
	},
	"tool.next.summary": {English: "What was accomplished in this iteration", Chinese: "本轮完成的工作"},
	"tool.done": {
		English: "Claim that the goal is fully met. Call this only when it is. " +
			"The claim is confirmed in a follow-up check before the loop closes. " +
			"reason: why the goal is met.",
		Chinese: "声明目标已经完全达到。仅在确实达到时调用。循环关闭前会进行后续验证。reason：说明为何已达到目标。",
	},
	"tool.done.reason": {English: "Why the goal is met (the claim to be checked)", Chinese: "达到目标的理由（待验证的声明）"},
	"tool.approve": {
		English: `Answer the loop's confirmation check: has the goal actually been reached? ` +
			`verdict "reached" closes the loop; verdict "not_reached" leaves it open so the work resumes. ` +
			"reason: your justification.",
		Chinese: `回答循环的验证问题：是否真的达到目标？verdict 为 "reached" 时关闭循环，为 "not_reached" 时继续执行。reason：给出理由。`,
	},
	"tool.approve.reason":    {English: "Why the goal is (or is not) reached", Chinese: "达到或未达到目标的理由"},
	"result.inactive":        {English: "No active loop. Start one with /loop.", Chinese: "没有活动循环。请用 /loop 启动。"},
	"result.done.forever":    {English: "loop_done is unavailable during a forever loop.", Chinese: "持续循环中不能调用 loop_done。"},
	"result.done.checking":   {English: "A completion claim is already being checked. Wait for its verdict.", Chinese: "正在验证一项完成声明。请等待验证结果。"},
	"result.done.reason":     {English: "loop_done needs a reason: state why the goal is met. The loop is still active.", Chinese: "loop_done 需要理由：请说明为何达到目标。循环仍在运行。"},
	"result.done.recorded":   {English: "Claim recorded — the goal is confirmed in the next turn before the loop closes.", Chinese: "已记录声明。下一轮将验证是否达到目标，再决定是否关闭循环。"},
	"result.save":            {English: "Could not save loop state: %s", Chinese: "无法保存循环状态：%s"},
	"result.approve.forever": {English: "loop_approve is unavailable during a forever loop.", Chinese: "持续循环中不能调用 loop_approve。"},
	"result.approve.phase":   {English: "loop_approve is only available while a completion claim is being checked.", Chinese: "只有在验证完成声明时才能调用 loop_approve。"},
	"result.approve.no":      {English: "Not confirmed. The loop stays open — keep working on the goal.", Chinese: "未经确认。循环保持运行，请继续完成目标。"},
	"result.next.forever":    {English: "loop_next is unavailable during a forever loop.", Chinese: "持续循环中不能调用 loop_next。"},
	"result.next.mode":       {English: "loop_next is only available in a count loop. The loop advances itself here.", Chinese: "loop_next 仅用于指定回合数的循环。当前循环会自动推进。"},
	"result.next.checking":   {English: "A completion claim is being checked. Wait for its verdict.", Chinese: "正在验证完成声明。请等待验证结果。"},
	"result.next.continue":   {English: "→ Continuing to iteration %d.", Chinese: "→ 继续第 %d 轮。"},
	"result.next.summary":    {English: " Summary: %s", Chinese: " 总结：%s"},
}

func loopText(language string, key i18n.Key, args ...any) string {
	text := loopCatalog.Text(language == config.LanguageChinese, key)
	if len(args) != 0 {
		return fmt.Sprintf(text, args...)
	}
	return text
}
