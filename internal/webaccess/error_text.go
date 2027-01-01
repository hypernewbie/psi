package webaccess

import (
	"context"
	"fmt"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/i18n"
	"github.com/hypernewbie/psi/internal/tools"
)

var errorCatalog = i18n.Catalog{
	"failed":                  {English: "%s failed: %s", Chinese: "%s 失败：%s"},
	"web-access":              {English: "web access", Chinese: "网页访问"},
	"unknown-tool":            {English: "unknown web tool %q", Chinese: "未知的网页工具 %q"},
	"cancelled":               {English: "cancelled", Chinese: "已取消"},
	"interrupted-tool":        {English: "tool cancelled", Chinese: "工具调用已取消"},
	"interrupted-content":     {English: "content operation interrupted", Chinese: "内容操作已中断"},
	"interrupted-find":        {English: "content search interrupted", Chinese: "内容查找已中断"},
	"disabled":                {English: "%s is disabled", Chinese: "%s 已禁用"},
	"unknown-argument":        {English: "unknown argument %q", Chinese: "未知参数 %q"},
	"exactly-one":             {English: "provide exactly one of %s or %s", Chinese: "%s 和 %s 必须且只能提供一个"},
	"exclusive":               {English: "%s and %s are mutually exclusive", Chinese: "%s 和 %s 不能同时提供"},
	"required":                {English: "%s is required", Chinese: "必须提供 %s"},
	"nonempty-string":         {English: "%s must be a non-empty string", Chinese: "%s 必须是非空字符串"},
	"string":                  {English: "%s must be a string", Chinese: "%s 必须是字符串"},
	"bytes-limit":             {English: "%s exceeds %d bytes", Chinese: "%s 超过 %d 字节"},
	"kib-limit":               {English: "%s exceeds %d KiB", Chinese: "%s 超过 %d KiB"},
	"entries-nonempty":        {English: "%s entries must be non-empty", Chinese: "%s 的元素不能为空"},
	"entries-nonempty-string": {English: "%s entries must be non-empty strings", Chinese: "%s 的元素必须是非空字符串"},
	"entry-kib-limit":         {English: "%s entry exceeds %d KiB", Chinese: "%s 的元素超过 %d KiB"},
	"array":                   {English: "%s must be an array of strings", Chinese: "%s 必须是字符串数组"},
	"array-limit":             {English: "%s accepts at most %d entries", Chinese: "%s 最多接受 %d 个元素"},
	"urls-count":              {English: "urls accepts 1 to %d entries", Chinese: "urls 接受 1 到 %d 个元素"},
	"integer":                 {English: "%s must be an integer", Chinese: "%s 必须是整数"},
	"range":                   {English: "%s is out of range", Chinese: "%s 超出范围"},
	"boolean":                 {English: "%s must be a boolean", Chinese: "%s 必须是布尔值"},
	"mode-disabled":           {English: "mode %q is not enabled", Chinese: "模式 %q 未启用"},
	"queries-empty":           {English: "queries must not be empty", Chinese: "queries 不能为空"},
	"num-results":             {English: "numResults must be between 1 and 20", Chinese: "numResults 必须介于 1 和 20 之间"},
	"include-content":         {English: "includeContent requires fetch_content to be enabled", Chinese: "includeContent 要求启用 fetch_content"},
	"recency-choice":          {English: "recencyFilter must be day, month, or year", Chinese: "recencyFilter 必须为 day、month 或 year"},
	"provider-choice":         {English: "provider must be auto, searxng, or exa", Chinese: "provider 必须为 auto、searxng 或 exa"},
	"unknown-provider":        {English: "unknown search provider", Chinese: "未知的搜索提供方"},
	"hostnames":               {English: "domainFilter entries must be ASCII hostnames", Chinese: "domainFilter 的元素必须是 ASCII 主机名"},
	"positive":                {English: "%s must be positive", Chinese: "%s 必须为正数"},
	"response-unknown":        {English: "unknown responseId (content may have been evicted)", Chinese: "未知的 responseId（内容可能已从缓存清除）"},
	"content-empty":           {English: "stored content is empty", Chinese: "已存内容为空"},
	"find-no-match":           {English: "findText did not match", Chinese: "findText 未找到匹配项"},
	"offset-past-end":         {English: "offset is past the end of the stored text", Chinese: "offset 超出已存文本的末尾"},
	"url-not-stored":          {English: "url is not in this response", Chinese: "此响应中没有该 url"},
	"stored-page-failed":      {English: "stored page fetch failed: %s", Chinese: "抓取已存页面失败：%s"},
	"result-not-stored":       {English: "that result has no stored content", Chinese: "该结果没有已存内容"},
	"overview-empty":          {English: "stored overview is empty", Chinese: "已存概览为空"},
	"page-not-stored":         {English: "that page has no stored text", Chinese: "该页面没有已存文本"},
	"all-fetch-failed":        {English: "%s: all %d requests failed", Chinese: "%s：全部 %d 个请求均失败"},
	"all-search-failed":       {English: "%s: all %d queries failed", Chinese: "%s：全部 %d 项查询均失败"},
	"deadline":                {English: "deadline exceeded", Chinese: "操作超时"},
	"blocked-destination":     {English: "destination is not public", Chinese: "目标不是公网地址"},
	"redirect-invalid":        {English: "redirect target is invalid", Chinese: "重定向目标无效"},
	"tls-failure":             {English: "tls failure", Chinese: "TLS 连接失败"},
	"lookup-failed":           {English: "lookup failed", Chinese: "域名解析失败"},
	"unsupported-encoding":    {English: "unsupported content encoding", Chinese: "不支持此内容编码"},
	"url-invalid":             {English: "url is invalid", Chinese: "url 无效"},
	"url-scheme":              {English: "url must use http or https", Chinese: "url 必须使用 http 或 https"},
	"url-no-host":             {English: "url must include a host", Chinese: "url 必须包含主机名"},
	"url-credentials":         {English: "url must not include credentials", Chinese: "url 不得包含凭据"},
	"url-zone":                {English: "url must not include an IPv6 zone", Chinese: "url 不得包含 IPv6 区域标识符"},
	"url-port":                {English: "url has an invalid port", Chinese: "url 的端口无效"},
	"body-interrupted":        {English: "body read interrupted", Chinese: "响应正文读取已中断"},
	"body-failed":             {English: "body read failed", Chinese: "无法读取响应正文"},
	"empty-response":          {English: "empty response", Chinese: "响应为空"},
	"unsupported-type":        {English: "unsupported content type", Chinese: "不支持此内容类型"},
	"html-conversion":         {English: "html conversion failed", Chinese: "HTML 转换失败"},
	"response-no-text":        {English: "response has no text", Chinese: "响应中没有文本"},
	"fetch-failed":            {English: "request failed", Chinese: "请求失败"},
	"search-failed":           {English: "search failed", Chinese: "搜索失败"},
}

func webErrorText(language string, key i18n.Key, args ...any) string {
	text := errorCatalog.Text(language == config.LanguageChinese, key)
	if len(args) != 0 {
		return fmt.Sprintf(text, args...)
	}
	return text
}

// resultDiagnostic separates the class code from display prose. Validators
// stay language-neutral; only the invocation's returned prose is translated.
type resultDiagnostic struct {
	class string
	key   i18n.Key
	args  []any
}

func (e resultDiagnostic) Error() string { return e.display("") }

func (e resultDiagnostic) display(language string) string {
	return e.class + ": " + webErrorText(language, e.key, e.args...)
}

func validationError(key i18n.Key, args ...any) error {
	return classifiedError(classValidation, key, args...)
}

func classifiedError(class string, key i18n.Key, args ...any) error {
	return resultDiagnostic{class: class, key: key, args: args}
}

func interruptedResult(ctx context.Context, key i18n.Key) error {
	switch ctx.Err() {
	case context.Canceled:
		return resultDiagnostic{class: classCancelled, key: "cancelled"}
	case context.DeadlineExceeded:
		return resultDiagnostic{class: classTimeout, key: key}
	default:
		return resultDiagnostic{class: classCancelled, key: key}
	}
}

func diagnosticText(language string, err error) string {
	if diagnostic, ok := err.(resultDiagnostic); ok {
		return diagnostic.display(language)
	}
	return err.Error()
}

// retainedFailure keeps only rendered error detail, not the original error or
// its arguments. An empty Chinese variant uses English.
// The store sanitizes, clips and charges both variants against its byte budget.
type retainedFailure struct {
	english, chinese string
}

func retainFailure(err error) retainedFailure {
	english := err.Error()
	chinese := diagnosticText(config.LanguageChinese, err)
	if chinese == english {
		chinese = ""
	}
	return retainedFailure{english: english, chinese: chinese}
}

func (f retainedFailure) text(language string) string {
	if language == config.LanguageChinese && f.chinese != "" {
		return f.chinese
	}
	return f.english
}

func webToolFailure(language, name, detail string) tools.Result {
	return webToolError(webErrorText(language, "failed", name, detail))
}

func webToolError(message string) tools.Result {
	text, _ := boundResult(message)
	return tools.Result{Content: []tools.Block{{Type: "text", Text: text}}, IsError: true}
}
