package session

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/skills"
	toolsummary "github.com/hypernewbie/psi/internal/tools"
)

type TranscriptKind string

const (
	KindUser            TranscriptKind = "user"
	KindAssistant       TranscriptKind = "assistant"
	KindThinking        TranscriptKind = "thinking"
	KindTool            TranscriptKind = "tool"
	KindCompaction      TranscriptKind = "compaction"
	KindBranchSummary   TranscriptKind = "branch_summary"
	KindSystemMarker    TranscriptKind = "system_marker"
	KindHistoryBoundary TranscriptKind = "history_boundary"
	KindNotice          TranscriptKind = "notice"
	// KindShell is one direct editor shell execution. It stays distinct from
	// model tool calls so replay can render the command and its outcome.
	KindShell TranscriptKind = "shell"
)

// TranscriptItem contains visible content and provenance, never hidden tool data.
type TranscriptItem struct {
	Kind        TranscriptKind
	Text        string
	ToolName    string
	ToolState   string
	ToolSummary event.ToolSummary
	SourceID    string
	BlockIDs    []string
	Historical  bool
	Note        string
	// Metadata values let the UI translate wrappers without parsing Text.
	TokensBefore  float64
	BranchSummary string
	// Shell executions carry display-safe command and outcome data. Text is
	// the retained output; none of these fields enter provider context.
	Command        string
	Excluded       bool
	ExitCode       *int
	Cancelled      bool
	Truncated      bool
	FullOutputPath string
}

func CurrentView(path []*Entry) []TranscriptItem {
	return timeline(BuildContextEntries(path), path, false)
}

func AllHistoryView(path []*Entry) []TranscriptItem {
	out := []TranscriptItem{{Kind: KindHistoryBoundary, Text: "Historical messages (display only, not model input)"}}
	return append(out, timeline(path, path, true)...)
}

type displayTool struct {
	name, state, note string
	call              bool
	webCall           *event.WebCall
	webResult         *event.WebResult
	summary           event.ToolSummary
}

// Join once across the whole selected view. A per-entry projection loses the
// result linkage and wrongly labels every completed historical call interrupted.
func displayTools(entries []*Entry) map[string]*displayTool {
	out := map[string]*displayTool{}
	for _, e := range entries {
		if e.Kind != "message" {
			continue
		}
		m := e.Message.Message
		if m.Assistant != nil {
			for _, b := range m.Assistant.Content {
				if b.Call == nil {
					continue
				}
				t := out[b.Call.ID]
				if t == nil {
					t = &displayTool{state: "interrupted", note: "outcome unknown"}
					out[b.Call.ID] = t
				}
				t.name, t.call = b.Call.Name, true
				// Web call data is joined only for retained calls of the three
				// web tools, by the existing call ID.
				if t.webCall == nil && e.web != nil && event.IsWebTool(b.Call.Name) {
					if call, ok := e.web.Calls[b.Call.ID]; ok {
						t.webCall = &call
					}
				}
			}
		}
		if tr := m.ToolResult; tr != nil {
			t := out[tr.ToolCallID]
			if t == nil {
				t = &displayTool{}
				out[tr.ToolCallID] = t
			}
			if t.name == "" {
				t.name = tr.ToolName
			}
			// Card data must belong to the retained call, not just share its ID.
			if t.webResult == nil && t.call && t.name == tr.ToolName && event.IsWebTool(tr.ToolName) &&
				e.web != nil && e.web.CallID == tr.ToolCallID {
				t.webResult = e.web.Result
			}
			t.state, t.note = "done", ""
			if tr.IsError {
				t.state = "failed"
			}
			var details struct {
				Outcome string `json:"psiOutcome"`
			}
			if json.Unmarshal(tr.Details, &details) == nil && tr.IsError {
				switch details.Outcome {
				case "cancelled":
					t.state = "cancelled"
				case "not_started":
					t.state = "not started"
				}
			}
		}
	}
	return out
}

func clearToolSummaries(display map[string]*displayTool, e *Entry) {
	if e == nil || e.Message == nil || e.Message.Message.Assistant == nil {
		return
	}
	for _, block := range e.Message.Message.Assistant.Content {
		if block.Call != nil {
			if t := display[block.Call.ID]; t != nil {
				t.summary = event.ToolSummary{}
			}
		}
	}
}

func addToolSummaries(display map[string]*displayTool, e *Entry, cwd, home string) {
	if e == nil || e.Message == nil || e.Message.Message.Assistant == nil {
		return
	}
	for _, block := range e.Message.Message.Assistant.Content {
		if block.Call == nil {
			continue
		}
		if t := display[block.Call.ID]; t != nil {
			if summary, ok := e.toolSummaries[block.Call.ID]; ok {
				t.summary = toolsummary.RebaseSummaryPath(summary, cwd, home)
			} else if block.Call.Arguments != nil && !event.IsWebTool(block.Call.Name) {
				// Web calls never fall back to their raw arguments; a session
				// without display metadata keeps a title-only card.
				t.summary = toolsummary.SummarizeArguments(block.Call.Name, block.Call.Arguments, cwd, home)
			}
			if t.webCall != nil || t.webResult != nil || event.IsWebTool(block.Call.Name) {
				web := event.WebDisplay{Result: t.webResult}
				if t.webCall != nil {
					web.Call = *t.webCall
				}
				t.summary.Web = &web
			}
		}
	}
}

func provenanceEntries(path []*Entry) map[string]*Entry {
	out := map[string]*Entry{}
	for _, e := range path {
		target := e.provenanceTarget
		if target == "" {
			var data json.RawMessage
			if e.Custom != nil && e.Custom.CustomType == "psi.input" {
				data = e.Custom.Data
			}
			if e.CustomMessage != nil && e.CustomMessage.CustomType == "psi.input" {
				data = e.CustomMessage.Details
			}
			var p struct {
				TargetID string `json:"targetId"`
			}
			if json.Unmarshal(data, &p) == nil {
				target = p.TargetID
			}
		}
		if target != "" {
			out[target] = e
		}
	}
	return out
}

func inputProvenance(path []*Entry) map[string]string {
	out := map[string]string{}
	for _, e := range path {
		var data json.RawMessage
		if e.Custom != nil && e.Custom.CustomType == "psi.input" {
			data = e.Custom.Data
		}
		if e.CustomMessage != nil && e.CustomMessage.CustomType == "psi.input" {
			data = e.CustomMessage.Details
		}
		if len(data) == 0 {
			continue
		}
		var p struct {
			TargetID   string `json:"targetId"`
			Invocation string `json:"invocation"`
		}
		if json.Unmarshal(data, &p) == nil && p.TargetID != "" && p.Invocation != "" {
			out[p.TargetID] = p.Invocation
		}
	}
	return out
}

func timeline(entries, path []*Entry, historical bool) []TranscriptItem {
	tools, inputs := displayTools(entries), inputProvenance(path)
	var out []TranscriptItem
	for _, e := range entries {
		addToolSummaries(tools, e, "", "")
		out = append(out, timelineEntry(e, tools, inputs, historical)...)
		clearToolSummaries(tools, e)
	}
	return out
}

func timelineEntry(e *Entry, tools map[string]*displayTool, inputs map[string]string, historical bool) []TranscriptItem {
	var out []TranscriptItem
	add := func(e *Entry, kind TranscriptKind, text string) {
		out = append(out, TranscriptItem{Kind: kind, Text: text, SourceID: e.ID(), Historical: historical})
	}
	switch e.Kind {
	case "message":
		m := e.Message.Message
		switch {
		case m.User != nil:
			text := timelineUserText(m.User.Content, nil)
			// A complete Pi skill block is its own display source. Only text
			// that cannot be rendered that way prefers the typed invocation.
			if _, ok := skills.ParseBlock(text); !ok && len(m.User.SkillBlocks) == 0 {
				if invocation, ok := inputs[e.ID()]; ok {
					text = invocation
				}
			}
			add(e, KindUser, text)
			for _, block := range m.User.SkillBlocks {
				add(e, KindUser, block)
			}
		case m.Assistant != nil:
			var text strings.Builder
			var thinking strings.Builder
			flush := func() {
				if text.Len() > 0 {
					add(e, KindAssistant, text.String())
					text.Reset()
				}
			}
			flushThinking := func() {
				if thinking.Len() > 0 {
					add(e, KindThinking, thinking.String())
					thinking.Reset()
				}
			}
			for _, b := range m.Assistant.Content {
				if b.Thinking != nil {
					run := strings.TrimSpace(b.Thinking.Thinking)
					if run == "" {
						continue
					}
					// A reasoning run keeps its place in the message order.
					flush()
					if thinking.Len() > 0 {
						thinking.WriteString("\n\n")
					}
					thinking.WriteString(run)
					continue
				}
				if b.Text != nil {
					flushThinking()
					text.WriteString(b.Text.Text)
				}
				if b.Call != nil {
					flushThinking()
					flush()
					t := tools[b.Call.ID]
					out = append(out, TranscriptItem{Kind: KindTool, Text: t.name + ": " + t.state, ToolName: t.name, ToolState: t.state, ToolSummary: t.summary, SourceID: e.ID(), BlockIDs: []string{b.Call.ID}, Note: t.note, Historical: historical})
				}
			}
			flushThinking()
			flush()
		case m.ToolResult != nil:
			t := tools[m.ToolResult.ToolCallID]
			if !t.call {
				name := t.name
				if name == "" {
					name = "tool"
				}
				out = append(out, TranscriptItem{Kind: KindTool, Text: name + ": " + t.state, ToolName: name, ToolState: t.state, ToolSummary: event.ToolSummary{Kind: name, Note: "historical result without retained call"}, SourceID: e.ID(), BlockIDs: []string{m.ToolResult.ToolCallID}, Note: "historical result without retained call", Historical: historical})
			}
		case m.BashExecution != nil:
			b := m.BashExecution
			state := "done"
			if b.Cancelled {
				state = "cancelled"
			} else if b.ExitCode == nil {
				state = "interrupted"
			} else if *b.ExitCode != 0 {
				state = "failed"
			}
			excluded := b.ExcludeFromContext != nil && *b.ExcludeFromContext
			fullPath := ""
			if b.FullOutputPath != nil {
				fullPath = *b.FullOutputPath
			}
			out = append(out, TranscriptItem{
				Kind: KindShell, Text: b.Output, ToolName: "bash", ToolState: state,
				SourceID: e.ID(), Historical: historical, Command: b.Command,
				Excluded: excluded, ExitCode: b.ExitCode, Cancelled: b.Cancelled,
				Truncated: b.Truncated, FullOutputPath: fullPath,
			})
		}
	case "compaction":
		// Pi renders every compaction entry as a collapsed summary box with the
		// token count; the summary itself only appears when expanded.
		out = append(out, TranscriptItem{Kind: KindCompaction, Text: CompactionCollapsedText(e.Compaction.TokensBefore),
			TokensBefore: e.Compaction.TokensBefore, SourceID: e.ID(), Historical: historical})
	case "branch_summary":
		out = append(out, TranscriptItem{Kind: KindBranchSummary, Text: "Branch: " + e.BranchSummary.Summary,
			BranchSummary: e.BranchSummary.Summary, SourceID: e.ID(), Historical: historical})
	case "custom_message":
		if e.CustomMessage.Display {
			add(e, KindAssistant, "["+e.CustomMessage.CustomType+"] "+timelineUserText(e.CustomMessage.Content, nil))
		}
	case "model_change", "thinking_level_change":
		// Durable state, not chat messages (Pi's sessionEntryToContextMessages).
	case "context_edit":
		add(e, KindSystemMarker, "Context edited (model context updated, transcript preserved).")
	}
	return out
}

// CompactionCollapsedText is Pi's collapsed compaction line. The token count
// uses the grouping of JavaScript's toLocaleString.
func CompactionCollapsedText(tokensBefore float64) string {
	return fmt.Sprintf("Compacted from %s tokens (Ctrl+O to expand)", LocaleNumber(tokensBefore))
}

// LocaleNumber renders a number with thousands separators and up to three
// fraction digits, like JavaScript's default toLocaleString.
func LocaleNumber(v float64) string {
	negative := ""
	if v < 0 {
		negative = "-"
		v = -v
	}
	integer := int64(v)
	fraction := v - float64(integer)
	digits := ""
	if fraction > 0 {
		digits = strconv.FormatFloat(fraction, 'f', 3, 64)
		digits = strings.TrimRight(strings.TrimPrefix(digits, "0."), "0")
	}
	grouped := strconv.FormatInt(integer, 10)
	var out []byte
	for i, digit := range []byte(grouped) {
		if i > 0 && (len(grouped)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, digit)
	}
	if digits != "" {
		return negative + string(out) + "." + digits
	}
	return negative + string(out)
}

func PromptRecall(path []*Entry) []string {
	inputs := inputProvenance(path)
	var out []string
	for _, e := range path {
		if e.Kind != "message" || e.Message == nil {
			continue
		}
		text := ""
		switch {
		case e.Message.Message.User != nil:
			text = timelineUserText(e.Message.Message.User.Content, nil)
			if invocation, ok := inputs[e.ID()]; ok {
				text = invocation
			}
		case e.Message.Message.BashExecution != nil:
			text = shellRecallText(e.Message.Message.BashExecution)
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		out = append(out, text)
	}
	if len(out) > 200 {
		out = out[len(out)-200:]
	}
	return out
}

// shellRecallText restores the submitted bang prefix. Only already-normalized
// commands are eligible: a leading or trailing space or a carriage return
// would become a different command after editor insertion normalization.
func shellRecallText(message *BashExecutionMessage) string {
	if message == nil || message.Command == "" || strings.TrimSpace(message.Command) != message.Command || strings.ContainsRune(message.Command, '\r') {
		return ""
	}
	prefix := "! "
	if message.ExcludeFromContext != nil && *message.ExcludeFromContext {
		prefix = "!! "
	}
	return prefix + message.Command
}

func timelineUserText(content any, raw []byte) string {
	blocks, err := UserBlocks(content)
	if err != nil {
		return "[unsupported content]"
	}
	var parts []string
	for _, b := range blocks {
		if b.Text != nil {
			parts = append(parts, b.Text.Text)
		}
		if b.Image != nil {
			parts = append(parts, "[image]")
		}
	}
	return strings.Join(parts, "\n")
}

func bashOutcome(b *BashExecutionMessage) string {
	if b.Cancelled {
		return "cancelled"
	}
	if b.ExitCode == nil {
		return "outcome unknown"
	}
	if *b.ExitCode != 0 {
		return fmt.Sprintf("exit %d", *b.ExitCode)
	}
	return "done"
}
