package app

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/i18n"
)

func TestAppCatalogsHaveBothLanguagesBeforeFallback(t *testing.T) {
	for name, catalog := range map[string]i18n.Catalog{
		"ac": acCatalog, "cli": cliCatalog, "context": contextCatalog, "mcp": mcpCatalog,
		"request": requestCatalog, "settings": settingsCatalog, "startup": startupCatalog,
		"usage": usageCatalog, "login": loginCatalog, "notices": noticesCatalog,
	} {
		for key, entry := range catalog {
			if strings.TrimSpace(entry.English) == "" || strings.TrimSpace(entry.Chinese) == "" {
				t.Errorf("%s/%s lacks English or Simplified Chinese text", name, key)
			} else if entry.English == entry.Chinese {
				t.Errorf("%s/%s is not translated", name, key)
			}
		}
	}
}

func TestCatalogFormatsUseCallArguments(t *testing.T) {
	for _, tc := range []struct {
		catalog i18n.Catalog
		key     i18n.Key
		args    []any
		kept    []string
	}{
		{noticesCatalog, "session.status", []any{"id-fixture", "", "file.jsonl", "cwd-fixture", "provider-id", "api-id", "requested-model", "returned-model", "low", 12, 321, 3.25, 4.5, 6.75, 7.25, 21.75, 31, "continuation-fixture"}, []string{"id-fixture", "file.jsonl", "provider-id", "requested-model", "returned-model", "321", "21.75", "continuation-fixture"}},
		{noticesCatalog, "activity.retry", []any{2, 3, 9}, []string{"2/3", "9"}},
		{loginCatalog, "logout.failed", []any{"credential-kind", "provider-name", errors.New("safe detail")}, []string{"credential-kind", "provider-name", "safe detail"}},
		{acCatalog, "threshold.default", []any{"200k", "40", "220k"}, []string{"200k", "40%", "220k"}},
		{acCatalog, "end-turn.syntax", nil, []string{"/ac end-turn", "percent%"}},
		{usageCatalog, "quota.zai", []any{"gauge", "72%"}, []string{"gauge", "72%"}},
		{requestCatalog, "syncboard.http-error", []any{uint32(500), "timeout"}, []string{"500", "timeout"}},
	} {
		t.Run(string(tc.key), func(t *testing.T) {
			entry, ok := tc.catalog[tc.key]
			if !ok || entry.English == "" || entry.Chinese == "" {
				t.Fatal("entry missing before fallback")
			}
			for language, text := range map[string]string{"en": entry.English, "zh": entry.Chinese} {
				if len(tc.args) != 0 {
					text = fmt.Sprintf(text, tc.args...)
				}
				if strings.Contains(text, "%!") {
					t.Errorf("%s format/argument mismatch: %q", language, text)
				}
				for _, want := range tc.kept {
					if !strings.Contains(text, want) {
						t.Errorf("%s result lost %q: %q", language, want, text)
					}
				}
			}
		})
	}
}
