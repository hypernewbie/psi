package app

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/hypernewbie/psi/internal/ac"
	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
)

func (r *runtime) handleACCommand(args string, out io.Writer, compact func(string), cancelTimer func(), timerPending func() bool, rescheduleTimer func()) {
	parts := strings.Fields(strings.TrimSpace(args))
	command := "help"
	if len(parts) > 0 {
		command = strings.ToLower(parts[0])
	}
	value := ""
	if len(parts) > 1 {
		value = strings.Join(parts[1:], " ")
	}
	report := func(message string) { fmt.Fprintln(out, terminal.Sanitize(message)) }

	switch command {
	case "help", "status":
		if command == "help" {
			report(r.acHelpText())
		} else {
			report(r.acStatusText())
		}
	case "compact":
		compact(value)
	case "threshold":
		switch strings.ToLower(value) {
		case "":
			report(r.acStatusText())
		case "default":
			target := ac.DefaultTargetPercent
			r.ac.SetTargetPercent(&target)
			report(r.acText("target.default"))
		case "off", "null", "none":
			r.ac.SetTargetPercent(nil)
			report(r.acText("target.off"))
		default:
			target, err := strconv.ParseFloat(value, 64)
			if err != nil || math.IsNaN(target) || math.IsInf(target, 0) || target <= 0 || target > 100 {
				report(r.acText("target.syntax"))
				return
			}
			r.ac.SetTargetPercent(&target)
			report(r.acText("target.set", strconv.FormatFloat(target, 'f', -1, 64)))
		}
	case "end-turn":
		if value == "" {
			report(r.acStatusText())
			return
		}
		if strings.EqualFold(value, "default") {
			threshold := ac.EndOfTurnThreshold{Unit: "percent", Value: ac.DefaultEndTurnPercent}
			r.ac.SetEndOfTurnThreshold(&threshold, true)
			report(r.acText("end-turn.default"))
			return
		}
		threshold, valid := ac.ParseEndOfTurnThreshold(value)
		if !valid {
			report(r.acText("end-turn.syntax"))
			return
		}
		r.ac.SetEndOfTurnThreshold(threshold, false)
		if threshold == nil {
			cancelTimer()
			report(r.acText("end-turn.off"))
		} else {
			report(r.acText("end-turn.set", r.formatACThreshold(threshold, 0, false)))
		}
	case "end-turn-delay":
		if value == "" {
			report(r.acStatusText())
			return
		}
		wasPending := timerPending()
		delay, valid := ac.ParseEndOfTurnDelay(value)
		if !valid {
			report(r.acText("end-turn.delay-range"))
			return
		}
		cancelTimer()
		r.ac.SetEndOfTurnDelay(delay)
		if delay == 0 {
			report(r.acText("end-turn.delay-immediate"))
		} else {
			report(r.acText("end-turn.delay-set", strconv.FormatFloat(delay.Minutes(), 'f', -1, 64)))
		}
		if wasPending {
			rescheduleTimer()
		}
	case "compactor":
		switch strings.ToLower(value) {
		case "":
			report(r.acStatusText())
		case "clear":
			r.ac.SetCompactorModel("")
			report(r.acText("compactor.cleared"))
		case "current":
			if r.ov.Provider == "" || r.ov.Model == "" {
				report(r.acText("compactor.no-model"))
				return
			}
			model := r.ov.Provider + "/" + r.ov.Model
			r.ac.SetCompactorModel(model)
			report(r.acText("compactor.set", model))
		default:
			report(r.acText("compactor.syntax"))
		}
	case "enable":
		r.ac.SetEnabled(true)
		report(r.acText("enabled"))
	case "disable":
		r.ac.SetEnabled(false)
		cancelTimer()
		report(r.acText("disabled"))
	default:
		report(r.acText("unknown-command", command, r.acHelpText()))
	}
}

func (r *runtime) acHelpText() string {
	return r.acText("help") + "\n\n" + r.acStatusText()
}

func (r *runtime) acStatusText() string {
	state := r.ac.Snapshot()
	proj, err := r.store.Projection()
	contextText := r.acText("status.unknown-context")
	window, tokens := r.cfg.Model.ContextWindow, 0
	if err == nil {
		usage, usageID, hasUsage := r.store.LastContextUsage()
		tokens = agent.ProjectedContextTokens(proj, r.cfg, usage, usageID, hasUsage)
		contextText = commaAC(tokens) + " / " + commaAC(window)
	}
	// Lead with the effective state so a paused controller is not mistaken for
	// active protection. pi-ac latches StoppedAfterError to avoid paying for the
	// same failed summary every turn; native threshold and manual requests stay
	// available while proactive attempts pause.
	effective := r.acText("status.enabled")
	switch {
	case !state.Enabled:
		effective = r.acText("status.disabled")
	case !r.settings.Compaction.Enabled:
		effective = r.acText("status.unavailable")
	case state.StoppedAfterError:
		effective = r.acText("status.paused")
	}
	piEnabled := r.acText("status.disabled")
	if r.settings.Compaction.Enabled {
		piEnabled = r.acText("status.enabled")
	}
	compactor := r.acText("status.compactor-active")
	if state.CompactorModel != "" {
		compactor = r.acText("status.compactor", state.CompactorModel)
	}
	lines := []string{
		r.acText("status.controller", effective),
		r.acText("status.context", contextText),
		r.acText("status.end-turn", r.formatACThreshold(state.EndOfTurnThreshold, window, state.EndOfTurnUsesDefault)),
		r.acText("status.end-turn-delay", r.formatACDelay(state.EndOfTurnDelay)),
		compactor,
	}
	if window > 0 {
		native := max(0, window-r.cfg.ReserveTokens)
		adaptive := r.acText("status.native-target")
		if state.TargetPercent != nil {
			threshold := min(native, int(float64(window)**state.TargetPercent/100), ac.DefaultTargetTokens)
			adaptive = r.acText("status.target-bounded", strconv.FormatFloat(*state.TargetPercent, 'f', -1, 64), commaAC(ac.DefaultTargetTokens), formatACTokens(threshold))
		}
		lines = append(lines,
			r.acText("status.target", adaptive),
			r.acText("status.native-threshold", formatACTokens(native), formatACTokens(r.cfg.ReserveTokens)),
			r.acText("status.growth", formatACTokens(state.Growth.EstimateNextTurnGrowth())),
		)
	}
	lines = append(lines, r.acText("status.native", piEnabled))
	if state.Compacting {
		lines = append(lines, r.acText("status.running"))
	}
	if state.StoppedAfterError {
		lines = append(lines, r.acText("status.stopped"))
	}
	if state.LastCompaction != nil {
		lines = append(lines, r.acText("status.last", state.LastCompaction.Source, formatACTokens(state.LastCompaction.TokensBefore)))
	}
	return strings.Join(lines, "\n")
}

// A compaction retained in the projection may contain an old assistant reply.
// Only a clean reply appended after the latest checkpoint can qualify the new
// context for another end-of-turn check, even when the provider omitted usage.
func hasAssistantAfterCompaction(path []*session.Entry) bool {
	foundAssistant := false
	for i := len(path) - 1; i >= 0; i-- {
		entry := path[i]
		if entry.Kind == "compaction" {
			return foundAssistant
		}
		if !foundAssistant && entry.Message != nil && entry.Message.Message.Assistant != nil {
			if session.IsFailureAssistant(entry.Message.Message) {
				return false
			}
			foundAssistant = true
		}
	}
	return false
}

func (r *runtime) formatACThreshold(threshold *ac.EndOfTurnThreshold, window int, useDefault bool) string {
	if threshold == nil {
		return r.acText("threshold.off")
	}
	if threshold.Unit == "tokens" {
		return r.acText("threshold.tokens", commaAC(int(threshold.Value)))
	}
	percent := strconv.FormatFloat(threshold.Value, 'f', -1, 64)
	if useDefault {
		effective := max(ac.DefaultEndTurnMinTokens, int(float64(window)*threshold.Value/100))
		return r.acText("threshold.default", formatACTokens(ac.DefaultEndTurnMinTokens), percent, formatACTokens(effective))
	}
	result := r.acText("threshold.percent", percent)
	if window > 0 {
		result += r.acText("threshold.estimated", formatACTokens(int(float64(window)*threshold.Value/100)))
	}
	return result
}

func (r *runtime) formatACDelay(delay time.Duration) string {
	minutes := delay.Minutes()
	if minutes == 0 {
		return r.acText("delay.immediate")
	}
	if minutes == 1 {
		return r.acText("delay.one-minute")
	}
	return r.acText("delay.minutes", strconv.FormatFloat(minutes, 'f', -1, 64))
}

func formatACTokens(tokens int) string {
	if tokens >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(tokens)/1_000_000)
	}
	if tokens >= 1_000 {
		if tokens%1_000 == 0 {
			return fmt.Sprintf("%dK", tokens/1_000)
		}
		return fmt.Sprintf("%.1fK", float64(tokens)/1_000)
	}
	return strconv.Itoa(tokens)
}

func commaAC(value int) string {
	negative := value < 0
	if negative {
		value = -value
	}
	text := strconv.Itoa(value)
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	if negative {
		return "-" + text
	}
	return text
}
