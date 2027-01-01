package provider

import (
	"fmt"

	"github.com/hypernewbie/psi/internal/i18n"
)

var missingAPIKeyCatalog = i18n.Catalog{
	"anthropic": {English: "no Anthropic credential: set ANTHROPIC_API_KEY or add an API-key entry to %s", Chinese: "缺少 Anthropic 凭据：请设置 ANTHROPIC_API_KEY，或在 %s 中添加 API 密钥条目"},
	"custom":    {English: "no %s credential: add an API-key entry to auth.json or configure providers.%s.apiKey in models.json", Chinese: "缺少 %s 凭据：请在 auth.json 中添加 API 密钥条目，或在 models.json 中配置 providers.%s.apiKey"},
	"builtin":   {English: "no %s credential: set %s, add an API-key entry to auth.json, or configure providers.%s.apiKey in models.json", Chinese: "缺少 %s 凭据：请设置 %s、在 auth.json 中添加 API 密钥条目，或在 models.json 中配置 providers.%s.apiKey"},
}

// Display formats the remediation without reading credentials or changing the
// error reported to callers that use Error.
func (e *MissingAPIKeyError) Display(language string) string {
	chinese := language == "zh"
	switch {
	case e.providerID == "anthropic":
		return fmt.Sprintf(missingAPIKeyCatalog.Text(chinese, "anthropic"), e.authPath)
	case e.providerName == "":
		return fmt.Sprintf(missingAPIKeyCatalog.Text(chinese, "custom"), e.providerID, e.providerID)
	default:
		return fmt.Sprintf(missingAPIKeyCatalog.Text(chinese, "builtin"), e.providerName, e.environment, e.providerID)
	}
}
