package app

import (
	"strings"

	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
)

func transcriptDocumentBlock(it session.TranscriptItem, language string) terminal.DocumentBlock {
	block := terminal.DocumentBlock{Text: it.Text, ToolName: it.ToolName, ToolState: it.ToolState,
		Summary: it.ToolSummary, Historical: it.Historical, CallID: it.SourceID}
	switch it.Kind {
	case session.KindUser:
		block.Kind = terminal.DocumentUser
	case session.KindAssistant:
		block.Kind = terminal.DocumentAssistant
	case session.KindThinking:
		block.Kind = terminal.DocumentThinking
	case session.KindTool:
		block.Kind = terminal.DocumentTool
		if it.Note != "" && !block.Summary.Available {
			block.Summary.Note = it.Note
		}
	case session.KindCompaction:
		// Pi labels every compaction entry the same way, collapsed by default.
		block.Kind = terminal.DocumentMetadata
		block.Label = startupText(language, "replay.compaction-label")
		if language == "zh" {
			block.Text = startupText(language, "replay.compacted", session.LocaleNumber(it.TokensBefore))
		}
	case session.KindBranchSummary:
		block.Kind, block.Label = terminal.DocumentMetadata, startupText(language, "replay.branch-label")
		if language == "zh" {
			block.Text = startupText(language, "replay.branch", it.BranchSummary)
		}
	case session.KindSystemMarker:
		block.Kind, block.Label = terminal.DocumentMetadata, startupText(language, "replay.session-label")
		block.Text = startupText(language, "replay.context-edited")
	case session.KindHistoryBoundary:
		block.Kind = terminal.DocumentBoundary
		block.Text = startupText(language, "replay.history-boundary")
	case session.KindShell:
		block.Kind = terminal.DocumentShell
		block.Shell = &terminal.ShellDisplay{
			Command: it.Command, Output: it.Text, State: it.ToolState,
			ExitCode: it.ExitCode, Excluded: it.Excluded,
			Truncated: it.Truncated, FullOutputPath: it.FullOutputPath,
		}
	case session.KindNotice:
		block.Kind = terminal.DocumentRaw
	default:
		block.Kind = terminal.DocumentRaw
	}
	return block
}

// invisibleTranscriptItem reports whether a reply or reasoning run carries
// only whitespace, so its block renders no row.
func invisibleTranscriptItem(it session.TranscriptItem) bool {
	return (it.Kind == session.KindAssistant || it.Kind == session.KindThinking) && strings.TrimSpace(it.Text) == ""
}

// replayActivationDocument retains only occurrences that reach the event-loop
// callback. A resize rebuild cannot expose entries from an interrupted walk.
func replayActivationDocument(add func(terminal.DocumentBlock) bool, act *Activation, isNew bool, activeID, language string) bool {
	if act.Store.Header().ID == activeID && !isNew {
		return true
	}
	if !add(terminal.DocumentBlock{Kind: terminal.DocumentBoundary, Text: startupText(language, "replay.session", terminal.Sanitize(act.Store.Header().ID))}) {
		return false
	}
	if act.Offline && act.OfflineErr != nil {
		text := startupText(language, "replay.offline", authFailureText(language, act.OfflineErr))
		if !add(terminal.DocumentBlock{Kind: terminal.DocumentNotice, Text: text, NoticeKind: terminal.NoticeWarning}) ||
			!add(terminal.DocumentBlock{Kind: terminal.DocumentGap}) {
			return false
		}
	}
	visible := map[string]bool{}
	toolPending := false
	complete, err := act.Store.Timeline(false, 0, func(it session.TranscriptItem) bool {
		if invisibleTranscriptItem(it) {
			// A whitespace-only reply shows nothing live and must not split
			// the tool batch around it on replay either.
			return true
		}
		visible[it.SourceID] = true
		if it.Kind != session.KindTool && toolPending {
			toolPending = false
		}
		if it.Kind == session.KindTool {
			toolPending = true
		}
		return add(transcriptDocumentBlock(it, language))
	})
	if err != nil {
		add(terminal.DocumentBlock{Kind: terminal.DocumentNotice, Text: startupText(language, "replay.unavailable", err.Error()), NoticeKind: terminal.NoticeError})
		return false
	}
	if !complete {
		return false
	}
	if toolPending && !add(terminal.DocumentBlock{Kind: terminal.DocumentGap}) {
		return false
	}
	return true
}
