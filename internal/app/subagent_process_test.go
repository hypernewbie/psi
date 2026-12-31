package app

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestSubagentWorkerLaunchValidation(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start := subagentTestStart("http://127.0.0.1:1/v1", "worker-invalid", 1000)
	for _, spec := range []subagentLaunchSpec{
		{Executable: "relative-worker", Dir: t.TempDir(), Start: start},
		{Executable: exe, Dir: "relative-work", Start: start},
		{Executable: exe, Dir: t.TempDir(), Start: subagentStart{Type: subagentFrameStart}},
	} {
		if proc, err := launchSubagentWorker(t.Context(), spec); err == nil || proc != nil {
			t.Errorf("invalid launch spec accepted: %+v", spec)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if proc, err := launchSubagentWorker(canceled, subagentLaunchSpec{Executable: exe, Dir: t.TempDir(), Start: start}); !errors.Is(err, context.Canceled) || proc != nil {
		t.Errorf("canceled launch = %v, %v", proc, err)
	}
}
