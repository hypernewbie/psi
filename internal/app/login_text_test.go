package app

import (
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

func TestLoginSelectorFollowsLanguage(t *testing.T) {
	r := &runtime{}
	r.settings.Language = config.LanguageChinese

	login := loginSelector(r)
	login.SetFilter("openai-codex")
	loginRows := strings.Join(login.RenderPickerRows(100, 15, true), "\n")
	if !strings.Contains(loginRows, "浏览器或设备代码登录") {
		t.Fatalf("login picker missing Chinese Codex method summary:\n%s", loginRows)
	}

	login.SetFilter("no-such-provider")
	if rows := strings.Join(login.RenderPickerRows(80, 10, true), "\n"); !strings.Contains(rows, "没有匹配的提供方") {
		t.Fatalf("missing Chinese provider search result:\n%s", rows)
	}

	methodRows := strings.Join(r.codexLoginMethodSelector().RenderPickerRows(80, 10, true), "\n")
	for _, want := range []string{"选择 OpenAI Codex 登录方式：", "浏览器登录（默认）", "设备代码登录（无头）", "Enter 确认 · Esc 取消"} {
		if !strings.Contains(methodRows, want) {
			t.Fatalf("Codex method picker missing %q:\n%s", want, methodRows)
		}
	}

	r.ov.Provider = "openai"
	logout := r.logoutSelector([]provider.StoredCredential{
		{ProviderID: "anthropic", Kind: provider.CredentialAPIKey},
		{ProviderID: "openai", Kind: provider.CredentialOAuth},
	})
	if selected := logout.SelectedItem(); selected == nil || selected.ID != "openai" {
		t.Fatal("logout picker did not preselect the active provider")
	}
	logoutRows := strings.Join(logout.RenderPickerRows(80, 10, true), "\n")
	for _, want := range []string{"已存凭据", "Anthropic · API 密钥", "OpenAI · OAuth 凭据"} {
		if !strings.Contains(logoutRows, want) {
			t.Fatalf("logout picker missing %q:\n%s", want, logoutRows)
		}
	}
}

func TestCodexLoginPanelFollowsLanguage(t *testing.T) {
	panel := codexLoginPanel{chinese: true, code: "ABCD-EFGH", link: "https://example.test/codex"}
	rows := strings.Join(panel.rows(80, 20, true, nil), "\n")
	for _, want := range []string{"输入代码：ABCD-EFGH", "正在等待身份验证", "登录 OpenAI Codex"} {
		if !strings.Contains(rows, want) {
			t.Fatalf("Chinese panel missing %q:\n%s", want, rows)
		}
	}

	panel.chinese = false
	rows = strings.Join(panel.rows(80, 20, true, nil), "\n")
	for _, want := range []string{"Enter code: ABCD-EFGH", "Waiting for authentication", "Login to OpenAI Codex"} {
		if !strings.Contains(rows, want) {
			t.Fatalf("English panel missing %q:\n%s", want, rows)
		}
	}
}
