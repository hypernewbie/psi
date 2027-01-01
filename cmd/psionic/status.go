package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/session"
)

const newChatStatus = "New chat — send a message to start."

func (c *conversation) statusReport(msg inboundMessage) string {
	status := c.readStatus(msg)
	model, _, _, _ := resolveModel(c.rt.models, status.model)
	window := model.ContextWindow
	contextLine := "unavailable"
	if window > 0 {
		contextLine = shortTokens(window) + " token window"
	}
	var details []string
	if status.store != nil {
		snapshot, err := status.store.ContextSnapshot()
		if err != nil {
			status.note = "Chat history unavailable."
		} else {
			turns := 0
			for _, entry := range snapshot.Path {
				if entry.Message != nil && entry.Message.Message.User != nil {
					turns++
				}
			}
			if turns > 0 || snapshot.HasUsage {
				used := agent.ProjectedContextTokens(snapshot.Projection, status.config, snapshot.UsageTokens, snapshot.UsageEntryID, snapshot.HasUsage)
				// The projection can include estimated tokens even when it has a
				// provider measurement to start from.
				contextLine = "~" + shortTokens(used) + " tokens"
				if window > 0 {
					contextLine = fmt.Sprintf("~%s / %s tokens (%.1f%%)", shortTokens(used), shortTokens(window), float64(used)/float64(window)*100)
				}
				if turns == 1 {
					details = append(details, "1 turn")
				} else if turns > 1 {
					details = append(details, fmt.Sprintf("%d turns", turns))
				}
			} else {
				status.note = newChatStatus
			}
		}
	}
	if status.note != "" && (status.note != newChatStatus || (!status.busy && status.queued == 0)) {
		details = append(details, status.note)
	}
	if status.busy {
		details = append(details, "Working")
	}
	if status.queued > 0 {
		details = append(details, fmt.Sprintf("%d queued", status.queued))
	}
	report := fmt.Sprintf("**Context:** %s\n**Model:** %s", contextLine, status.model)
	if len(details) > 0 {
		report += "\n" + strings.Join(details, " · ")
	}
	return report
}

type conversationStatus struct {
	store  *session.Store
	model  string
	config agent.Config
	busy   bool
	queued int
	note   string
}

// readStatus uses the open store when it matches the route's current scope.
// Otherwise it inspects the saved session without preparing a turn, taking a
// session lease, or changing the route. An expired session is left alone.
func (c *conversation) readStatus(msg inboundMessage) conversationStatus {
	private := c.rt.isOwnerDM(msg)
	scope := scopeKey(c.rt.routeTools(msg))
	policy := resolveResetPolicy(c.rt.settings.Session, resetType(msg), c.rt.resetOverride(msg.ChannelID))
	now := time.Now()

	c.mu.Lock()
	status := conversationStatus{
		model: c.modelRef(), busy: c.running || c.runStop != nil, queued: len(c.turns),
	}
	if c.store != nil {
		fresh, _ := sessionFresh(c.started, c.last, now, policy)
		if c.private == private && c.scope == scope && (status.busy || fresh) {
			status.store, status.config = c.store, c.lastConfig
		} else {
			status.note = "Next message starts a new chat."
		}
		c.mu.Unlock()
		return status
	}
	state, _, err := c.rt.state.route(c.key)
	c.mu.Unlock()
	if err == nil {
		if state.Model != "" {
			status.model = state.Model
		}
		started, last := state.sessionTimes(now)
		fresh, _ := sessionFresh(started, last, now, policy)
		switch {
		case state.SessionID == "":
			status.note = newChatStatus
		case state.Private != private || state.Scope != scope || state.Workspace != c.rt.agent.Workspace || !fresh:
			status.note = "Next message starts a new chat."
		default:
			status.store, err = c.rt.state.inspectSession(c.key, state.SessionID, c.rt.agent.Workspace)
		}
	}
	if err != nil {
		c.rt.logger.Printf("conversation %s: status unavailable (%T)", shortKey(c.key), err)
		status.note = "Chat history unavailable."
	}
	return status
}

func shortTokens(tokens int) string {
	switch {
	case tokens < 1000:
		return strconv.Itoa(tokens)
	case tokens < 100_000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(tokens)/1e3), ".0") + "k"
	case tokens < 999_500: // Above this, rounding to the nearest thousand yields 1M.
		return fmt.Sprintf("%.0fk", float64(tokens)/1e3)
	default:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(tokens)/1e6), ".0") + "M"
	}
}
