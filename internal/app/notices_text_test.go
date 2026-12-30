package app

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/terminal"
)

func TestLocalizedFollowsStoredLanguage(t *testing.T) {
	r := testSettingsRuntime(t)
	r.settings.Language = config.LanguageChinese
	if got, want := r.localized("notice.models-json-error", "boom"), "models.json 错误：boom"; got != want {
		t.Fatalf("localized notice = %q, want %q", got, want)
	}
	if got, want := r.localizedError("error.use-model").Error(), "使用 /model [provider/]model"; got != want {
		t.Fatalf("localized error = %q, want %q", got, want)
	}

	r.settings.Language = config.LanguageEnglish
	if got, want := r.localized("notice.models-json-error", "boom"), "models.json error: boom"; got != want {
		t.Fatalf("localized notice = %q, want %q", got, want)
	}
}

func TestLocalizedFallsBackToEnglish(t *testing.T) {
	r := testSettingsRuntime(t)
	r.settings.Language = ""
	r.options.Language = ""
	got := r.localized("notice.request-cancelled")
	if got != noticesCatalog["notice.request-cancelled"].English {
		t.Fatalf("localized notice = %q, want English default", got)
	}
}

func TestAuthFailureTextFollowsLanguage(t *testing.T) {
	_, _, missing := provider.SelectProviderAPIKey(map[string]string{}, filepath.Join(t.TempDir(), "auth.json"), "deepseek", "")
	if !missingAPIKey(missing) {
		t.Fatalf("missing key error = %T, want typed absence", missing)
	}
	r := testSettingsRuntime(t)
	r.authErr = missing
	r.settings.Language = config.LanguageChinese
	if got, want := r.authFailureText(), "缺少 DeepSeek 凭据：请设置 DEEPSEEK_API_KEY、在 auth.json 中添加 API 密钥条目，或在 models.json 中配置 providers.deepseek.apiKey"; got != want {
		t.Fatalf("Chinese missing-key notice = %q, want %q", got, want)
	}
	r.settings.Language = config.LanguageEnglish
	if got, want := r.authFailureText(), "no DeepSeek credential: set DEEPSEEK_API_KEY, add an API-key entry to auth.json, or configure providers.deepseek.apiKey in models.json"; got != want {
		t.Fatalf("English missing-key notice = %q, want %q", got, want)
	}

	authPath := filepath.Join(t.TempDir(), "auth.json")
	writeAppFile(t, authPath, `{}`)
	codexErr := (&provider.CodexAuth{Path: authPath}).Check()
	if codexErr == nil {
		t.Fatal("empty auth.json satisfied the Codex login check")
	}
	r.authErr = codexErr
	r.settings.Language = config.LanguageChinese
	if got, want := r.authFailureText(), "没有 Codex OAuth 登录；请运行 /login openai-codex（不会回退到 API 密钥）"; got != want {
		t.Fatalf("Chinese Codex notice = %q, want %q", got, want)
	}
	r.settings.Language = config.LanguageEnglish
	if got, want := r.authFailureText(), "no Codex OAuth login; run /login openai-codex (no API-key fallback)"; got != want {
		t.Fatalf("English Codex notice = %q, want %q", got, want)
	}
}

// TestRefreshPresentationTracksLanguage proves a language-only settings change
// reaches the console snapshot that renders notice prefixes and picker hints.
func TestRefreshPresentationTracksLanguage(t *testing.T) {
	r := testSettingsRuntime(t)
	input, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	console := terminal.NewConsole(input, io.Discard)
	defer console.Close()

	r.settings.Language = config.LanguageEnglish
	r.refreshPresentation(console)
	if got := console.GetPresentation().Language; got != config.LanguageEnglish {
		t.Fatalf("presentation language = %q, want en", got)
	}
	r.settings.Language = config.LanguageChinese
	r.refreshPresentation(console)
	if got := console.GetPresentation().Language; got != config.LanguageChinese {
		t.Fatalf("presentation language after settings change = %q, want zh", got)
	}
}
