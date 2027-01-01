package terminal

import (
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/event"
)

func TestToolDocumentUsesPresentationLanguage(t *testing.T) {
	exitCode := 7
	block := DocumentBlock{Kind: DocumentTool, ToolName: "bash", ToolState: "failed", Summary: event.ToolSummary{
		Kind: "bash", Command: "fixture --literal", Available: true, ExitCode: &exitCode,
	}}
	for _, tc := range []struct{ language, want string }{
		{"zh", "失败（退出码 7）"},
		{"en", "failed (exit 7)"},
	} {
		presentation := PresentationSnapshot{Language: tc.language, NoColor: true, Display: DefaultDisplaySettings()}
		const width = 37
		rows := FormatDocumentBlock(block, width, presentation)
		if len(rows) != 1 || !strings.Contains(rows[0], "fixture") || !strings.Contains(rows[0], tc.want) || CellWidth(rows[0]) >= width {
			t.Errorf("%s tool row lost status or command, or exceeded width: %q", tc.language, rows)
		}
	}
}

func TestWebDocumentLocalizesStatusNotData(t *testing.T) {
	web := &event.WebDisplay{
		Call: event.WebCall{Title: "get_content fixture · find 1", Mode: "raw", HasFind: true},
		Result: &event.WebResult{
			Kind: event.WebResultContent, Title: "Opaque title", Chars: 40, HasChars: true,
			HasRange: true, RangeStart: 11, RangeEnd: 20, Preview: []string{"fixture payload"},
		},
	}
	block := DocumentBlock{Kind: DocumentTool, ToolName: "get_search_content", ToolState: "done", Summary: event.ToolSummary{Web: web}}
	presentation := PresentationSnapshot{Language: "zh", NoColor: true, Display: DefaultDisplaySettings()}
	presentation.Display.ExpandWeb = true
	const width = 48
	rows := FormatDocumentBlock(block, width, presentation)
	text := strings.Join(rows, "\n")
	for _, want := range []string{"读取内容 fixture · 查找 1 项", "模式：raw", "Opaque title（40 字符，显示 11-20）", "fixture payload"} {
		if !strings.Contains(text, want) {
			t.Errorf("Chinese web card lost %q: %q", want, text)
		}
	}
	for _, row := range rows {
		if CellWidth(row) >= width {
			t.Errorf("web card exceeded width: %q", row)
		}
	}
	web.Call.HasFind = false
	web.Result.Title = "Search results"
	legacy := strings.Join(FormatDocumentBlock(block, width, presentation), "\n")
	if !strings.Contains(legacy, "fixture · find 1") || !strings.Contains(legacy, "Search results（40 字符") {
		t.Fatalf("unmarked title text was translated as a display label: %q", legacy)
	}
	web.Result.SearchOverview = true
	overview := strings.Join(FormatDocumentBlock(block, width, presentation), "\n")
	if !strings.Contains(overview, "搜索结果（40 字符") {
		t.Fatalf("generated overview title was not translated: %q", overview)
	}
	block.ToolState = "interrupted"
	text = strings.Join(FormatDocumentBlock(block, width, presentation), "\n")
	if !strings.Contains(text, "结果未知") || strings.Contains(text, "fixture payload") {
		t.Fatalf("interrupted card showed a success result or omitted the outcome: %q", text)
	}
}
