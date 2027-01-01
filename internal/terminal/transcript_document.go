package terminal

import (
	"strings"

	"github.com/hypernewbie/psi/internal/event"
	pitheme "github.com/hypernewbie/psi/internal/theme"
)

// DocumentKind identifies display-safe source retained for resize relayout.
type DocumentKind string

const (
	DocumentRaw       DocumentKind = "raw"
	DocumentUser      DocumentKind = "user"
	DocumentAssistant DocumentKind = "assistant"
	DocumentThinking  DocumentKind = "thinking"
	DocumentTool      DocumentKind = "tool"
	DocumentMetadata  DocumentKind = "metadata"
	DocumentBoundary  DocumentKind = "boundary"
	DocumentNotice    DocumentKind = "notice"
	DocumentGap       DocumentKind = "gap"
	// DocumentStatus is Pi's showStatus: a blank spacer row and one dim line.
	// A new status replaces the previous one when nothing else followed it.
	DocumentStatus DocumentKind = "status"
	// DocumentWarning is Pi's plain warning-colored chat text without the
	// showWarning prefix, such as the untrusted-project notice.
	DocumentWarning DocumentKind = "warning"
	// DocumentAccent is Pi's accent-colored chat text, such as the /new
	// confirmation.
	DocumentAccent DocumentKind = "accent"
	// DocumentShell is one direct shell block with its own header and outcome.
	DocumentShell DocumentKind = "shell"
)

// DocumentBlock stores display source, not provider context. Each value is one
// displayed occurrence, so callers can intentionally show the same source twice.
type DocumentBlock struct {
	Kind       DocumentKind
	Text       string
	Label      string
	ToolName   string
	ToolState  string
	CallID     string
	Summary    event.ToolSummary
	Historical bool
	NoticeKind NoticeKind
	Streaming  bool
	Shell      *ShellDisplay
}

// FormatDocumentBlock lays out one retained block at the current terminal width.
func FormatDocumentBlock(block DocumentBlock, width int, presentation PresentationSnapshot) []string {
	width = max(1, width)
	noColor, display, theme := presentation.NoColor, presentation.Display, presentation.Theme
	switch block.Kind {
	case DocumentUser:
		return formatUserMessage(block.Text, width, noColor, display, presentation.Language, theme)
	case DocumentAssistant:
		if block.Streaming {
			return RenderMarkdownWithDisplay(block.Text, width, noColor, display, theme)
		}
		return FormatAssistantMessageWithDisplay(block.Text, width, noColor, display, theme)
	case DocumentThinking:
		if block.Streaming {
			// A live run exists only after non-whitespace reasoning arrived.
			// Hidden mode has no fragment tail, so the ledger owns the label.
			if display.HideThinking {
				return formatThinkingLabel(width, noColor, display, presentation.Language, theme)
			}
			return RenderThinkingMarkdown(block.Text, width, noColor, display, theme)
		}
		return formatThinkingBlock(block.Text, width, noColor, display, presentation.Language, theme)
	case DocumentTool:
		name, state := block.ToolName, block.ToolState
		if name == "" {
			name, state, _ = strings.Cut(block.Text, ": ")
		}
		summary := block.Summary
		if summary.Kind == "" {
			summary.Kind = name
		}
		return formatToolRows(summary, name, state, width, noColor, display, presentation.Language, theme)
	case DocumentMetadata:
		return FormatMetadataMessage(block.Label, block.Text, width, noColor, display, theme)
	case DocumentBoundary:
		return []string{"--- " + Sanitize(block.Text) + " ---", ""}
	case DocumentNotice:
		return formatNoticeWithDisplay(block.NoticeKind, block.Text, width, noColor, display, presentation.Language, theme)
	case DocumentGap:
		return []string{""}
	case DocumentStatus:
		return formatStatusMessage(block.Text, width, noColor, theme)
	case DocumentWarning:
		return formatColoredMessage(block.Text, TokenWarning, width, noColor, theme)
	case DocumentAccent:
		return formatColoredMessage(block.Text, TokenAccent, width, noColor, theme)
	case DocumentShell:
		if block.Shell == nil {
			return nil
		}
		shell := *block.Shell
		shell.Language = presentation.Language
		shell.Expanded = display.ExpandShell
		return FormatShellBlock(shell, width, noColor, theme)
	case DocumentRaw:
		return formatRawDocument(block.Text, width, display)
	default:
		return nil
	}
}

// FormatThinkingLabel renders Pi's collapsed reasoning label.
func FormatThinkingLabel(width int, noColor bool, display DisplaySettings, palette ...*pitheme.Theme) []string {
	return formatThinkingLabel(width, noColor, display, "en", palette...)
}

func formatThinkingLabel(width int, noColor bool, display DisplaySettings, language string, palette ...*pitheme.Theme) []string {
	row := StyledRow{Spans: []StyledSpan{{Text: display.transcriptIndent() + chromeText(language, "thinking.label"), Token: TokenThinkingText, Italic: true}}}
	var selected *pitheme.Theme
	if len(palette) > 0 {
		selected = palette[0]
	}
	return []string{row.SerializeWithTheme(selected, colorDisabled(PresentationSnapshot{NoColor: noColor}))}
}

// FormatThinkingBlock renders one reasoning run. An empty run renders
// nothing, like Pi. A hidden run collapses to the label.
func FormatThinkingBlock(source string, width int, noColor bool, display DisplaySettings, palette ...*pitheme.Theme) []string {
	return formatThinkingBlock(source, width, noColor, display, "en", palette...)
}

func formatThinkingBlock(source string, width int, noColor bool, display DisplaySettings, language string, palette ...*pitheme.Theme) []string {
	if strings.TrimSpace(source) == "" {
		return nil
	}
	if display.HideThinking {
		return formatThinkingLabel(width, noColor, display, language, palette...)
	}
	stream := NewMarkdownStream(max(1, width), noColor)
	stream.SetDisplay(display)
	stream.SetStyle(thinkingStyle())
	if len(palette) > 0 {
		stream.SetTheme(palette[0])
	}
	stable := stream.feedStable(source)
	rows := append(stable, stream.Finish()...)
	if len(rows) > 0 {
		rows = append(rows, "")
	}
	return rows
}

// FormatDocument lays out the complete displayed ledger. Tool rows stay grouped
// until a non-tool block or an explicit gap ends the group.
func FormatDocument(blocks []DocumentBlock, width int, presentation PresentationSnapshot) []string {
	return formatDocument(blocks, width, presentation, nil)
}

// replace supplies the settled rows of an active block on redraw. Tool and
// gap handling must stay the same on either side of the replacement.
func formatDocument(blocks []DocumentBlock, width int, presentation PresentationSnapshot, replace func(int) ([]string, bool)) []string {
	var rows []string
	toolPending := false
	for i, block := range blocks {
		if block.Kind != DocumentTool && block.Kind != DocumentGap && toolPending {
			rows = append(rows, "")
			toolPending = false
		}
		var blockRows []string
		replaced := false
		if replace != nil {
			blockRows, replaced = replace(i)
		}
		if !replaced {
			blockRows = FormatDocumentBlock(block, width, presentation)
		}
		rows = append(rows, blockRows...)
		if block.Kind == DocumentTool {
			toolPending = true
		}
		if block.Kind == DocumentGap {
			toolPending = false
		}
	}
	return rows
}

func formatRawDocument(text string, width int, display DisplaySettings) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if text == "" {
		return nil
	}
	text = strings.TrimSuffix(text, "\n")
	lines := strings.Split(text, "\n")
	rows := make([]string, 0, len(lines))
	for _, line := range lines {
		plain := Sanitize(line)
		if plain == "" {
			rows = append(rows, "")
			continue
		}
		if display.SoftWrap {
			rows = append(rows, strings.ReplaceAll(plain, "\t", " "))
			continue
		}
		wrapped := wrapMarkdown([]StyledSpan{{Text: plain, Token: TokenText}}, max(1, width-1), nil, nil)
		for _, row := range wrapped {
			rows = append(rows, Sanitize(row.Plain()))
		}
	}
	return rows
}
