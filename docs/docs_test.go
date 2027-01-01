package docs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEveryTopicResolves(t *testing.T) {
	for _, topic := range Topics {
		for _, language := range []string{"en", "zh"} {
			path := topic.Name + ".md"
			other := "[简体中文](zh/" + path + ")"
			if language == "zh" {
				other = "[English](../" + path + ")"
				path = filepath.Join("zh", path)
			}
			source, err := os.ReadFile(path)
			if err != nil {
				t.Error(err)
				continue
			}
			body, ok := GetForLanguage(topic.Name, language)
			if !ok || strings.TrimSpace(body) == "" || body != string(source) || !strings.Contains(body, other) {
				t.Errorf("topic %q (%s) did not resolve to its paired source", topic.Name, language)
			}
		}
	}
}

func TestListMatchesTopics(t *testing.T) {
	for _, language := range []string{"en", "zh"} {
		t.Run(language, func(t *testing.T) {
			list := ListForLanguage(language)
			lines := strings.Split(strings.TrimSuffix(list, "\n"), "\n")
			if len(lines) != len(Topics) {
				t.Fatalf("list has %d lines, want %d:\n%s", len(lines), len(Topics), list)
			}
			for i, line := range lines {
				summary, ok := strings.CutPrefix(line, Topics[i].Name+" - ")
				if !ok || strings.TrimSpace(summary) == "" {
					t.Errorf("line %d = %q, want ID %q and a summary", i, line, Topics[i].Name)
				}
				if language == "zh" && summary == Topics[i].Summary {
					t.Errorf("line %d uses the English summary in Chinese", i)
				}
			}
			if !strings.HasSuffix(list, "\n") {
				t.Error("list must end with a newline")
			}
		})
	}
}

func TestInternalDocsStayHidden(t *testing.T) {
	for _, language := range []string{"en", "zh"} {
		for _, name := range []string{"acceptance", "ui-acceptance", "reference-manifest", "plan5-acceptance", "zh/index", "../index", "./index"} {
			if body, ok := GetForLanguage(name, language); ok {
				t.Errorf("GetForLanguage(%q, %q) returned %d bytes, want not found", name, language, len(body))
			}
		}
	}
}
