package app

import (
	"fmt"

	"github.com/hypernewbie/psi/internal/i18n"
)

var acCatalog = i18n.Catalog{
	"help": {
		English: `psi-ac: adaptive context compaction controls

Usage: /ac [help] or /ac <command> [arguments]
/autocompact is an alias for /ac.
/ac compact [focus]       cancel active work, compact, and resume if unfinished
/ac status                show thresholds, growth forecast, and last compaction
/ac threshold <default|1-100|off> set the predictive target
/ac end-turn <default|off|token-count|percent%> set final-run threshold
/ac end-turn-delay <minutes> wait before final-run compaction; default 10, zero is immediate
/ac compactor current|clear select or clear the summary model
/ac enable | disable      toggle proactive compaction

Defaults: adaptive min(230K, 50%); end-turn max(200K, 40%) after 10 minutes.
Settings are session-local. Pi's configured compaction reserve remains the safety threshold.`,
		Chinese: `psi-ac：自适应上下文压缩控制

用法：/ac [help] 或 /ac <command> [arguments]
/autocompact 是 /ac 的别名。
/ac compact [focus]       取消当前操作并压缩；未完成的工作会继续
/ac status                显示阈值、增长预测和上次压缩
/ac threshold <default|1-100|off> 设置预测目标
/ac end-turn <default|off|token-count|percent%> 设置运行结束时的阈值
/ac end-turn-delay <minutes> 设置运行结束后的等待时间；默认 10 分钟，0 表示立即压缩
/ac compactor current|clear 选择或清除摘要模型
/ac enable | disable      开启或关闭主动压缩

默认值：自适应目标取 230K 和 50% 中的较小值；运行结束 10 分钟后，阈值取 200K 和 40% 中的较大值。
设置仅在本会话有效。Pi 的压缩预留设置仍用于确定安全阈值。`,
	},
	"unknown-command":          {English: "Unknown /ac command: %s\n\n%s", Chinese: "未知的 /ac 命令：%s\n\n%s"},
	"target.default":           {English: "Adaptive target reset to 50% or 230,000 tokens, whichever is lower.", Chinese: "自适应目标已重置为 50% 或 230,000 个令牌，取较小值。"},
	"target.off":               {English: "Adaptive percentage target disabled for this session; growth forecasting still uses psi's threshold.", Chinese: "已关闭本会话的自适应百分比目标；增长预测仍使用 Psi 的阈值。"},
	"target.syntax":            {English: "Usage: /ac threshold <default|1-100|off>", Chinese: "用法：/ac threshold <default|1-100|off>"},
	"target.set":               {English: "Adaptive compaction target set to %s%%, capped at 230,000 tokens, for this session.", Chinese: "本会话的自适应压缩目标已设为 %s%%，上限为 230,000 个令牌。"},
	"end-turn.default":         {English: "End-of-turn compaction reset to 200,000 tokens or 40%, whichever is higher.", Chinese: "运行结束时的压缩阈值已重置为 200,000 个令牌或 40%，取较大值。"},
	"end-turn.syntax":          {English: "Usage: /ac end-turn <default|off|token-count|percent%>", Chinese: "用法：/ac end-turn <default|off|token-count|percent%>"},
	"end-turn.off":             {English: "End-of-turn compaction disabled for this session.", Chinese: "已关闭本会话在运行结束时的压缩。"},
	"end-turn.set":             {English: "End-of-turn compaction threshold set to %s.", Chinese: "运行结束时的压缩阈值已设为 %s。"},
	"end-turn.delay-range":     {English: "End-of-turn delay must be between 0 and 35,791.39 minutes.", Chinese: "运行结束后的延迟必须为 0 到 35,791.39 分钟。"},
	"end-turn.delay-immediate": {English: "End-of-turn compaction delay set to 0 minutes (immediate).", Chinese: "运行结束后的压缩延迟已设为 0 分钟（立即压缩）。"},
	"end-turn.delay-set":       {English: "End-of-turn compaction delay set to %s minute(s).", Chinese: "运行结束后的压缩延迟已设为 %s 分钟。"},
	"compactor.cleared":        {English: "Compactor cleared; compaction will use the active model.", Chinese: "已清除摘要模型；压缩将使用当前模型。"},
	"compactor.no-model":       {English: "No active model is available to save as the compactor.", Chinese: "没有可用的当前模型可设为摘要模型。"},
	"compactor.set":            {English: "Compactor set to %s for this session.", Chinese: "本会话的摘要模型已设为 %s。"},
	"compactor.syntax":         {English: "Usage: /ac compactor <current|clear>", Chinese: "用法：/ac compactor <current|clear>"},
	"enabled":                  {English: "Automatic compaction enabled.", Chinese: "自动压缩已开启。"},
	"disabled":                 {English: "Automatic compaction disabled. psi's native compaction remains available.", Chinese: "已关闭自动压缩。仍可使用 Psi 的内置压缩。"},
	"status.unknown-context":   {English: "unknown / unknown", Chinese: "未知 / 未知"},
	"status.enabled":           {English: "enabled", Chinese: "开启"},
	"status.disabled":          {English: "disabled", Chinese: "关闭"},
	"status.unavailable":       {English: "unavailable (native automatic compaction is off)", Chinese: "不可用（内置自动压缩已关闭）"},
	"status.paused":            {English: "paused after an error; use /ac enable to retry", Chinese: "出错后已暂停；使用 /ac enable 重试"},
	"status.controller":        {English: "pi-ac: automatic compaction %s", Chinese: "pi-ac：自动压缩%s"},
	"status.context":           {English: "context: %s", Chinese: "上下文：%s"},
	"status.end-turn":          {English: "end-of-turn compaction: %s", Chinese: "运行结束时压缩：%s"},
	"status.end-turn-delay":    {English: "end-of-turn delay: %s", Chinese: "运行结束后的延迟：%s"},
	"status.compactor":         {English: "compactor model: %s", Chinese: "摘要模型：%s"},
	"status.compactor-active":  {English: "compactor model: active model (no switch)", Chinese: "摘要模型：当前模型（不切换）"},
	"status.native-target":     {English: "Pi threshold", Chinese: "Pi 阈值"},
	"status.target-bounded":    {English: "%s%% or %s tokens (whichever is lower; ~%s)", Chinese: "%s%% 或 %s 个令牌（取较小值；约 %s）"},
	"status.target":            {English: "adaptive target: %s", Chinese: "自适应目标：%s"},
	"status.native-threshold":  {English: "Pi threshold: ~%s · reserve %s", Chinese: "Pi 阈值：约 %s · 预留 %s"},
	"status.growth":            {English: "recent growth forecast: ~%s", Chinese: "近期增长预测：约 %s"},
	"status.native":            {English: "Pi auto-compaction: %s", Chinese: "Pi 自动压缩：%s"},
	"status.running":           {English: "compaction: running", Chinese: "压缩：进行中"},
	"status.stopped":           {English: "adaptive compaction stopped after an error; use /ac enable to retry", Chinese: "自适应压缩因错误停止；使用 /ac enable 重试"},
	"status.last":              {English: "last compaction: %s · ~%s before", Chinese: "上次压缩：%s · 压缩前约 %s"},
	"threshold.off":            {English: "off", Chinese: "关闭"},
	"threshold.tokens":         {English: "%s tokens", Chinese: "%s 个令牌"},
	"threshold.default":        {English: "%s tokens or %s%% of context window (whichever is higher) (~%s)", Chinese: "%s 个令牌或上下文窗口的 %s%%（取较大值，约 %s）"},
	"threshold.percent":        {English: "%s%% of context window", Chinese: "上下文窗口的 %s%%"},
	"threshold.estimated":      {English: " (~%s)", Chinese: "（约 %s）"},
	"delay.immediate":          {English: "0 minutes (immediate)", Chinese: "0 分钟（立即）"},
	"delay.one-minute":         {English: "1 minute", Chinese: "1 分钟"},
	"delay.minutes":            {English: "%s minutes", Chinese: "%s 分钟"},
}

func (r *runtime) acText(key i18n.Key, args ...any) string {
	text := acCatalog.Text(r.chineseUI(), key)
	if len(args) == 0 {
		return text
	}
	return fmt.Sprintf(text, args...)
}
