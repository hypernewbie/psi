package app

import (
	"os"
	"testing"
	"time"
)

func stopDetailTestREPL(t *testing.T, input *os.File, result <-chan error) {
	t.Helper()
	writeUsageKeys(t, input, "\x03")
	writeUsageKeys(t, input, "/quit\r")
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("REPL did not exit")
	}
}
