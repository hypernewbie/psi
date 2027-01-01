package app

import (
	"fmt"

	"github.com/hypernewbie/psi/internal/i18n"
)

var usageCatalog = i18n.Catalog{
	"quota.codex":                      {English: "Codex: %s Left", Chinese: "Codex：剩余 %s"},
	"quota.zai":                        {English: "GLM 5h %s Left", Chinese: "GLM 5 小时剩余 %s"},
	"quota.opencode-go":                {English: "Go R%s W%s M%s", Chinese: "Go 滚动%s 周%s 月%s"},
	"quota.deepseek-unavailable":       {English: "DeepSeek unavailable", Chinese: "DeepSeek 不可用"},
	"title":                            {English: "Usage · %s", Chinese: "用量 · %s"},
	"loading":                          {English: "Loading…", Chinese: "正在加载……"},
	"codex.plan":                       {English: "Plan: %s", Chinese: "计划：%s"},
	"codex.rate":                       {English: "Rate limit", Chinese: "用量限制"},
	"codex.credits-available":          {English: "Credits: available", Chinese: "额度：可用"},
	"codex.credits-none":               {English: "Credits: none", Chinese: "额度：无"},
	"codex.credits-unlimited":          {English: "Credits: unlimited", Chinese: "额度：不限量"},
	"codex.credits-not-unlimited":      {English: "Credits unlimited: no", Chinese: "额度不限量：否"},
	"codex.credits-balance":            {English: "Credits: %s", Chinese: "额度：%s"},
	"codex.spend":                      {English: "Spend control: %s", Chinese: "支出限制：%s"},
	"codex.individual":                 {English: "Individual limit: %s", Chinese: "个人限额：%s"},
	"codex.individual-label":           {English: "Individual limit", Chinese: "个人限额"},
	"codex.individual-used":            {English: "Individual limit used: %s", Chinese: "已用个人额度：%s"},
	"codex.individual-remaining":       {English: "Individual limit remaining: %s", Chinese: "剩余个人额度：%s"},
	"codex.additional":                 {English: "Additional limit %d", Chinese: "附加限额 %d"},
	"codex.reached":                    {English: "reached", Chinese: "已达到"},
	"codex.not-reached":                {English: "not reached", Chinese: "未达到"},
	"codex.limit-state":                {English: "Limit %s", Chinese: "限额：%s"},
	"codex.allowed":                    {English: "%s: allowed", Chinese: "%s：允许使用"},
	"codex.blocked":                    {English: "%s: blocked", Chinese: "%s：禁止使用"},
	"codex.primary":                    {English: "Primary", Chinese: "主要窗口"},
	"codex.secondary":                  {English: "Secondary", Chinese: "次要窗口"},
	"codex.reset-at":                   {English: "%s reset %s", Chinese: "%s 重置时间：%s"},
	"codex.reset-after":                {English: "%s reset in %d seconds", Chinese: "%s 将在 %d 秒后重置"},
	"codex.reason-rate":                {English: "Rate limit reached", Chinese: "已达到用量限制"},
	"codex.reason-owner-credits":       {English: "Workspace owner credits depleted", Chinese: "工作区所有者额度已用尽"},
	"codex.reason-member-credits":      {English: "Workspace member credits depleted", Chinese: "工作区成员额度已用尽"},
	"codex.reason-owner-limit":         {English: "Workspace owner usage limit reached", Chinese: "已达到工作区所有者用量上限"},
	"codex.reason-member-limit":        {English: "Workspace member usage limit reached", Chinese: "已达到工作区成员用量上限"},
	"codex.reason-unknown":             {English: "Rate limit reason unknown", Chinese: "用量受限原因未知"},
	"window.five-hour":                 {English: "5 hour", Chinese: "5 小时"},
	"window.rolling":                   {English: "Rolling", Chinese: "滚动"},
	"window.weekly":                    {English: "Weekly", Chinese: "每周"},
	"window.monthly":                   {English: "Monthly", Chinese: "每月"},
	"window.generic":                   {English: "Window", Chinese: "窗口"},
	"window.unavailable":               {English: "%-8s unavailable", Chinese: "%-8s 不可用"},
	"window.left":                      {English: "%-8s %s left", Chinese: "%-8s 剩余 %s"},
	"window.unlimited":                 {English: "%s unlimited", Chinese: "%s 不限量"},
	"limit-reached":                    {English: "Limit reached", Chinese: "已达上限"},
	"account.available":                {English: "Account available", Chinese: "账户可用"},
	"account.unavailable":              {English: "Account unavailable", Chinese: "账户不可用"},
	"account.balance":                  {English: "Balance: %s %s", Chinese: "余额：%s %s"},
	"account.granted":                  {English: "  Granted: %s %s", Chinese: "  赠送：%s %s"},
	"account.topped-up":                {English: "  Topped up: %s %s", Chinese: "  充值：%s %s"},
	"accounts":                         {English: "Accounts", Chinese: "账户"},
	"accounts.status":                  {English: "Accounts: %s", Chinese: "账户：%s"},
	"accounts.empty":                   {English: "no eligible accounts · Esc close", Chinese: "没有符合条件的账户 · Esc 关闭"},
	"accounts.hint":                    {English: "↑↓ highlight · Enter load · PgUp/PgDn scroll · Esc close", Chinese: "↑↓ 选择 · Enter 加载 · PgUp/PgDn 翻页 · Esc 关闭"},
	"accounts.checking":                {English: "checking local credentials…", Chinese: "正在检查本地凭据……"},
	i18n.Key(usageReasonUnsupported):   {English: string(usageReasonUnsupported), Chinese: "不支持此提供方"},
	i18n.Key(usageReasonInactive):      {English: string(usageReasonInactive), Chinese: "提供方未激活"},
	i18n.Key(usageReasonIneligible):    {English: string(usageReasonIneligible), Chinese: "提供方不符合条件"},
	i18n.Key(usageReasonNoCredential):  {English: string(usageReasonNoCredential), Chinese: "没有可用凭据"},
	i18n.Key(usageReasonAuthBusy):      {English: string(usageReasonAuthBusy), Chinese: "凭据存储正忙"},
	i18n.Key(usageReasonChangedConfig): {English: string(usageReasonChangedConfig), Chinese: "模型配置已更改"},
	i18n.Key(usageReasonChangedKey):    {English: string(usageReasonChangedKey), Chinese: "凭据已更改"},
	i18n.Key(usageReasonRejectedKey):   {English: string(usageReasonRejectedKey), Chinese: "凭据被拒绝"},
	i18n.Key(usageReasonRateLimited):   {English: string(usageReasonRateLimited), Chinese: "请求频率受限"},
	i18n.Key(usageReasonTimeout):       {English: string(usageReasonTimeout), Chinese: "请求超时"},
	i18n.Key(usageReasonTransient):     {English: string(usageReasonTransient), Chinese: "服务暂不可用"},
	i18n.Key(usageReasonUnreadable):    {English: string(usageReasonUnreadable), Chinese: "无法读取用量响应"},
	"refusal":                          {English: "Usage unavailable: %s.", Chinese: "无法获取用量：%s。"},
	"refusal-provider":                 {English: "Usage unavailable for %s: %s.", Chinese: "无法获取 %s 的用量：%s。"},
	"reason-sentence":                  {English: "%s.", Chinese: "%s。"},
	"no-model-config":                  {English: "Usage unavailable: no model configuration.", Chinese: "无法获取用量：没有模型配置。"},
	"syntax":                           {English: "Usage: use /usage [provider].", Chinese: "用法：/usage [provider]。"},
	"ambiguous-provider":               {English: "Usage: provider name is ambiguous.", Chinese: "无法确定提供方：名称不唯一。"},
	"unknown-provider":                 {English: "Usage: unknown provider.", Chinese: "未知提供方。"},
	"consent.title":                    {English: usageConsentTitle, Chinese: "自定义推理端点"},
	"consent.warning":                  {English: "Send this credential directly to %s, not the gateway?", Chinese: "要将此凭据直接发送给 %s，而不是网关吗？"},
	"consent.hint":                     {English: "↑↓ select · Enter confirm · Esc cancel", Chinese: "↑↓ 选择 · Enter 确认 · Esc 取消"},
	"consent.cancel":                   {English: "Cancel", Chinese: "取消"},
	"consent.send-once":                {English: "Send once", Chinese: "仅发送一次"},
	"consent.clipped":                  {English: "Usage canceled. Enlarge the terminal and try again.", Chinese: "已取消查询。请放大终端后重试。"},
	"consent.changed":                  {English: "Usage canceled. Account configuration changed.", Chinese: "已取消查询。账户配置已变更。"},
	"busy":                             {English: "Usage request already in progress.", Chinese: "正在查询用量。"},
}

func usageText(chinese bool, key i18n.Key, args ...any) string {
	text := usageCatalog.Text(chinese, key)
	if len(args) != 0 {
		return fmt.Sprintf(text, args...)
	}
	return text
}

func usageReasonSentence(chinese bool, reason usageReason) string {
	return usageText(chinese, "reason-sentence", usageText(chinese, i18n.Key(reason)))
}
