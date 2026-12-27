package app

import (
	"strings"

	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
	pitheme "github.com/hypernewbie/psi/internal/theme"
)

// toolBatchSpacing keeps adjacent calls compact and separates the next block.
// A streaming timeline retains it across one-item callbacks.
type toolBatchSpacing struct{ pending bool }

func (s *toolBatchSpacing) finish(emit func(string) bool) bool {
	if !s.pending {
		return true
	}
	s.pending = false
	return emit("")
}

func renderTimeline(print func(string), items []session.TranscriptItem) {
	renderTimelineChecked(func(s string) bool { print(s); return true }, items)
}

// The checked path lets the actual event loop stop between bounded output
// batches. Merely splitting a string into batches does not make replay cancellable.
func renderTimelineChecked(emit func(string) bool, items []session.TranscriptItem) bool {
	return renderTimelineAtWidth(emit, items, 80)
}

func renderTimelineAtWidth(emit func(string) bool, items []session.TranscriptItem, width int, palette ...*pitheme.Theme) bool {
	return renderTimelineAtWidthWithDisplay(emit, items, width, terminal.DefaultDisplaySettings(), palette...)
}

func renderTimelineAtWidthWithDisplay(emit func(string) bool, items []session.TranscriptItem, width int, display terminal.DisplaySettings, palette ...*pitheme.Theme) bool {
	return renderTimelineAtWidthWithDisplayAndColor(emit, items, width, display, false, palette...)
}

func renderTimelineAtWidthWithDisplayAndColor(emit func(string) bool, items []session.TranscriptItem, width int, display terminal.DisplaySettings, noColor bool, palette ...*pitheme.Theme) bool {
	var spacing toolBatchSpacing
	return renderTimelineItems(emit, items, width, display, noColor, &spacing, palette...) && spacing.finish(emit)
}

// visibleTimelineLines reports whether rendered rows carry any non-space
// content; blank-only rows are an invisible item.
func visibleTimelineLines(lines []string) bool {
	for _, line := range lines {
		if strings.TrimSpace(terminal.Sanitize(line)) != "" {
			return true
		}
	}
	return false
}

func renderTimelineItems(emit func(string) bool, items []session.TranscriptItem, width int, display terminal.DisplaySettings, noColor bool, spacing *toolBatchSpacing, palette ...*pitheme.Theme) bool {
	for _, it := range items {
		var lines []string
		switch it.Kind {
		case session.KindUser:
			lines = terminal.FormatUserMessageWithDisplay(it.Text, width, noColor, display, palette...)
		case session.KindAssistant:
			lines = terminal.FormatAssistantMessageWithDisplay(it.Text, width, noColor, display, palette...)
		case session.KindThinking:
			lines = terminal.FormatThinkingBlock(it.Text, width, noColor, display, palette...)
		case session.KindTool:
			name, state := it.ToolName, it.ToolState
			if name == "" {
				name, state, _ = strings.Cut(it.Text, ": ")
			}
			summary := it.ToolSummary
			if summary.Kind == "" {
				summary.Kind = name
			}
			if it.Note != "" && !summary.Available {
				summary.Note = it.Note
			}
			lines = terminal.FormatToolRowsWithDisplay(summary, name, state, width, noColor, display, palette...)
		case session.KindCompaction:
			lines = terminal.FormatMetadataMessage("[compaction] ", it.Text, width, noColor, display, palette...)
		case session.KindBranchSummary:
			lines = terminal.FormatMetadataMessage("[branch] ", it.Text, width, noColor, display, palette...)
		case session.KindSystemMarker:
			lines = terminal.FormatMetadataMessage("[session] ", it.Text, width, noColor, display, palette...)
		case session.KindHistoryBoundary:
			lines = []string{"--- " + terminal.Sanitize(it.Text) + " ---", ""}
		case session.KindShell:
			lines = terminal.FormatShellBlock(terminal.ShellDisplay{
				Command: it.Command, Output: it.Text, State: it.ToolState,
				ExitCode: it.ExitCode, Excluded: it.Excluded,
				Truncated: it.Truncated, FullOutputPath: it.FullOutputPath,
				Expanded: display.ExpandShell,
			}, width, noColor, palette...)
		case session.KindNotice:
			lines = []string{terminal.Sanitize(it.Text)}
		}
		if !visibleTimelineLines(lines) {
			// A whitespace-only reply shows nothing and must not open a gap
			// in the tool batch around it, exactly like the live stream.
			continue
		}
		if it.Kind != session.KindTool && !spacing.finish(emit) {
			return false
		}
		for _, line := range lines {
			if !emit(line) {
				return false
			}
		}
		if it.Kind == session.KindTool && len(lines) > 0 {
			spacing.pending = true
		}
	}
	return true
}

func replayActivation(print func(string), act *Activation, isNew bool, activeID string) {
	replayActivationChecked(func(s string) bool { print(s); return true }, act, isNew, activeID)
}

func replayActivationChecked(emit func(string) bool, act *Activation, isNew bool, activeID string) bool {
	return replayActivationAtWidth(emit, act, isNew, activeID, 80)
}

func replayActivationAtWidth(emit func(string) bool, act *Activation, isNew bool, activeID string, width int, palette ...*pitheme.Theme) bool {
	return replayActivationAtWidthWithDisplay(emit, act, isNew, activeID, width, terminal.DefaultDisplaySettings(), palette...)
}

func replayActivationAtWidthWithDisplay(emit func(string) bool, act *Activation, isNew bool, activeID string, width int, display terminal.DisplaySettings, palette ...*pitheme.Theme) bool {
	return replayActivationAtWidthWithDisplayAndColor(emit, act, isNew, activeID, width, display, false, palette...)
}

func replayActivationAtWidthWithDisplayAndColor(emit func(string) bool, act *Activation, isNew bool, activeID string, width int, display terminal.DisplaySettings, noColor bool, palette ...*pitheme.Theme) bool {
	if act.Store.Header().ID == activeID && !isNew {
		return true
	}
	if !emit("--- session "+terminal.Sanitize(act.Store.Header().ID)+" ---") || !emit("") {
		return false
	}
	if act.Offline && act.OfflineErr != nil {
		notice := strings.Join(terminal.FormatNotice(terminal.NoticeWarning, "Offline: "+act.OfflineErr.Error()+" (history readable, continuation blocked)", width, noColor, palette...), "\n")
		if !emit(notice) || !emit("") {
			return false
		}
	}
	var spacing toolBatchSpacing
	complete, err := act.Store.Timeline(false, 0, func(it session.TranscriptItem) bool {
		return renderTimelineItems(emit, []session.TranscriptItem{it}, width, display, noColor, &spacing, palette...)
	})
	if err != nil {
		notice := strings.Join(terminal.FormatNotice(terminal.NoticeError, "History unavailable: "+err.Error(), width, noColor, palette...), "\n")
		emit(notice)
		return false
	}
	if !complete || !spacing.finish(emit) {
		return false
	}
	return true
}
