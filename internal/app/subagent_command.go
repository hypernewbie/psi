package app

import (
	"errors"
	"strings"
)

type subagentAction uint8

const (
	subagentList subagentAction = iota
	subagentEnable
	subagentDisable
	subagentInspect
	subagentStop
	subagentSend
)

type subagentDisablePolicy uint8

const (
	subagentOffDefault subagentDisablePolicy = iota
	subagentOffFinish
	subagentOffCancel
)

type subagentCommand struct {
	action     subagentAction
	limit      int
	files      bool
	off        subagentDisablePolicy
	runID      string
	correction string
}

type subagentStopConfirmation struct {
	requestedID string // Empty when the user omitted the ID.
	runID       string // The run that was resolved when the hint was shown.
}

// parseSubagentCommand takes the argument already trimmed by terminal.ParseCommand.
func parseSubagentCommand(arg string) (subagentCommand, error) {
	if arg == "" {
		return subagentCommand{action: subagentList}, nil
	}
	word, rest, hasRest := strings.Cut(arg, " ")
	switch word {
	case "on":
		limit := 1
		option, tail, _ := strings.Cut(rest, " ")
		if option == "parallel" {
			limit, rest = subagentParallelLimit, tail
		}
		if rest == "" || rest == "files" {
			return subagentCommand{action: subagentEnable, limit: limit, files: rest == "files"}, nil
		}
	case "off":
		switch rest {
		case "":
			return subagentCommand{action: subagentDisable, off: subagentOffDefault}, nil
		case "finish":
			return subagentCommand{action: subagentDisable, off: subagentOffFinish}, nil
		case "cancel":
			return subagentCommand{action: subagentDisable, off: subagentOffCancel}, nil
		}
	case "stop":
		if !hasRest {
			return subagentCommand{action: subagentStop}, nil
		}
	case "send":
		if hasRest {
			return subagentCommand{action: subagentSend, correction: rest}, nil
		}
	}

	// An enable or disable keyword can also be a run ID, as in `on stop`.
	if !validSubagentID(word) {
		return subagentCommand{}, errors.New("Invalid researcher run ID.")
	}
	verb, correction, hasCorrection := strings.Cut(rest, " ")
	switch {
	case rest == "":
		return subagentCommand{action: subagentInspect, runID: word}, nil
	case verb == "stop" && !hasCorrection:
		return subagentCommand{action: subagentStop, runID: word}, nil
	case verb == "send" && hasCorrection:
		return subagentCommand{action: subagentSend, runID: word, correction: correction}, nil
	default:
		return subagentCommand{}, errors.New("Use /agents [<id>], /agents on [parallel] [files], /agents off [finish|cancel], /agents [<id>] stop, or /agents [<id>] send <text>.")
	}
}
