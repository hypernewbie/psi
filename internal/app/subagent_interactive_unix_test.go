//go:build acceptance && unix

package app

import "testing"

func startSubagentInteractivePTY(t *testing.T, binary string, dirs subagentAcceptanceDirs, args ...string) subagentInteractivePTY {
	return startReviewProcess(t, dirs.home, dirs.work, dirs.agentDir, binary, "", args...)
}
