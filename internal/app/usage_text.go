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
