//go:build acceptance && (unix || windows)

package app

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/session"
)

var subagentBeforeBinary = flag.String("psi-subagent-before", "", "path to the baseline executable for the never-enabled request comparison")

func TestSubagentNeverEnabledRequests(t *testing.T) {
	candidate := subagentAcceptanceBinary(t)
	if *subagentBeforeBinary == "" {
		t.Skip("requires -psi-subagent-before for the same-host comparison")
	}
	before, err := filepath.Abs(*subagentBeforeBinary)
	if err != nil {
		t.Fatal(err)
	}
	dirs := subagentAcceptanceSetup(t)
	const prompt = "Answer the never-enabled fixture prompt."
	const answer = "Never-enabled request answered."
	type relevantRequest struct {
		System []string
		Tools  string
	}
	requests := make(chan relevantRequest, 2)
	server := subagentAcceptanceProvider(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []subagentAcceptanceMessage
			Tools    json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 || req.Messages[len(req.Messages)-1].Content != prompt {
			t.Error("invalid never-enabled fixture request")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		picked := relevantRequest{Tools: string(req.Tools)}
		for _, msg := range req.Messages {
			if msg.Role == "system" {
				picked.System = append(picked.System, msg.Content)
			}
		}
		select {
		case requests <- picked:
		default:
			t.Error("unexpected repeat inference request")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, subagentCompletionSSE(answer))
	})
	subagentInteractiveProfile(t, dirs, server.URL)
	args := []string{"--no-session", "--session-dir", dirs.session, "--deny-project", "--no-context-files", "--no-skills", "--no-mcp"}
	for _, mode := range []string{"interactive", "rpc"} {
		ok := t.Run(mode, func(t *testing.T) {
			var got []relevantRequest
			for _, binary := range []string{before, candidate} {
				if mode == "interactive" {
					q := startSubagentInteractivePTY(t, binary, dirs, args...)
					q.prompt()
					q.write(prompt + "\r")
					q.wait(answer)
					q.write("/quit\r")
					q.finish()
				} else {
					runSubagentNeverEnabledRPC(t, binary, dirs, args, prompt, answer)
				}
				select {
				case request := <-requests:
					got = append(got, request)
				default:
					t.Fatalf("%s did not send a model request", binary)
				}
				// The process has exited; count its requests before starting the next one.
				select {
				case <-requests:
					t.Fatalf("%s sent more than one model request", binary)
				default:
				}
			}
			if !reflect.DeepEqual(got[0], got[1]) || len(got[1].System) == 0 || strings.Contains(strings.Join(got[1].System, "\n"), "<researcher>") || strings.Contains(got[1].Tools, `"agent_spawn"`) {
				t.Fatal("never-enabled system content or tool definitions changed")
			}
		})
		if !ok {
			return // Do not compare a later process with an unconsumed request.
		}
	}
}

func runSubagentNeverEnabledRPC(t *testing.T, binary string, dirs subagentAcceptanceDirs, args []string, prompt, answer string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, append([]string{"--mode", "rpc"}, args...)...)
	cmd.Dir = dirs.work
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if err := json.NewEncoder(stdin).Encode(map[string]string{"id": "fixture", "type": "prompt", "message": prompt}); err != nil {
		_ = stdin.Close()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	settled, answered := false, false
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		var event struct {
			Type    string
			Aborted bool
			Message session.AgentMessage
		}
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Errorf("invalid RPC event: %v", err)
			continue
		}
		switch event.Type {
		case "message_end":
			if msg := event.Message.Assistant; msg != nil {
				answered = len(msg.Content) == 1 && msg.Content[0].Text != nil && msg.Content[0].Text.Text == answer
			}
		case "agent_settled":
			settled = answered && !event.Aborted
			_ = stdin.Close()
		}
	}
	waitErr := cmd.Wait()
	if !settled || scanner.Err() != nil || waitErr != nil {
		t.Fatalf("never-enabled RPC prompt did not settle with the expected answer: %v, %v", scanner.Err(), waitErr)
	}
}
