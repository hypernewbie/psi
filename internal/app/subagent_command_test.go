package app

import "testing"

func TestParseSubagentCommand(t *testing.T) {
	for _, tc := range []struct {
		arg  string
		want subagentCommand
	}{
		{"", subagentCommand{action: subagentList}},
		{"on", subagentCommand{action: subagentEnable, limit: 1}},
		{"on parallel", subagentCommand{action: subagentEnable, limit: subagentParallelLimit}},
		{"on files", subagentCommand{action: subagentEnable, limit: 1, files: true}},
		{"on parallel files", subagentCommand{action: subagentEnable, limit: subagentParallelLimit, files: true}},
		{"off", subagentCommand{action: subagentDisable, off: subagentOffDefault}},
		{"off finish", subagentCommand{action: subagentDisable, off: subagentOffFinish}},
		{"off cancel", subagentCommand{action: subagentDisable, off: subagentOffCancel}},
		{"run-1", subagentCommand{action: subagentInspect, runID: "run-1"}},
		{"stop", subagentCommand{action: subagentStop}},
		{"run-1 stop", subagentCommand{action: subagentStop, runID: "run-1"}},
		{"on stop", subagentCommand{action: subagentStop, runID: "on"}},
		{"send on parallel files", subagentCommand{action: subagentSend, correction: "on parallel files"}},
		{"run-1 send use  two spaces", subagentCommand{action: subagentSend, runID: "run-1", correction: "use  two spaces"}},
	} {
		t.Run(tc.arg, func(t *testing.T) {
			got, err := parseSubagentCommand(tc.arg)
			if err != nil || got != tc.want {
				t.Fatalf("parseSubagentCommand(%q) = %+v, %v; want %+v", tc.arg, got, err, tc.want)
			}
		})
	}
	for _, arg := range []string{"on files parallel", "on parallel  files", "on parallel files extra", "off cancel extra", "-invalid stop", "run-1 stop extra", "run-1 send"} {
		t.Run(arg, func(t *testing.T) {
			if got, err := parseSubagentCommand(arg); err == nil {
				t.Fatalf("parseSubagentCommand(%q) accepted as %+v", arg, got)
			}
		})
	}
}
