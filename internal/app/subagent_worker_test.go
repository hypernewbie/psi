package app

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestParseSubagentWorkerMode(t *testing.T) {
	for _, args := range [][]string{
		{"--mode", "worker"},
		{"--mode=worker"},
		{"--mode", "worker", "--"},
		{"--mode", "worker", "--mode", "worker"},
	} {
		o, _, err := Parse(args)
		if err != nil || o.Mode != "worker" || len(o.Messages) != 0 {
			t.Fatalf("Parse(%q) = %+v, %v", args, o, err)
		}
	}
	if _, _, err := Parse([]string{"--mode", "worker", "--model", "synthetic"}); err == nil || displayCLIError("zh", err).Error() != "--mode worker 只接受 --mode，不接受 --model" {
		t.Fatalf("localized worker flag error = %v", err)
	}
	if _, _, err := Parse([]string{"--mode", "worker", "synthetic"}); err == nil || displayCLIError("zh", err).Error() != "--mode worker 不接受位置参数或非空的 -- 后续参数" {
		t.Fatalf("localized worker positional error = %v", err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--mode", "worker", "prompt"}, "--mode worker accepts no positional arguments or nonempty -- tail"},
		{[]string{"--mode", "worker", "--", "--prompt"}, "--mode worker accepts no positional arguments or nonempty -- tail"},
		{[]string{"--mode", "worker", "--model", "synthetic"}, "--mode worker accepts only --mode, not --model"},
		{[]string{"--mode", "worker", "--no-mcp"}, "--mode worker accepts only --mode, not --no-mcp"},
		{[]string{"--mode", "worker", "--language", "zh"}, "--mode worker accepts only --mode, not --language"},
	} {
		_, _, err := Parse(tc.args)
		if err == nil || err.Error() != tc.want {
			t.Errorf("Parse(%q) = %v, want %q", tc.args, err, tc.want)
		}
	}
}

func TestSubagentWorkerRejectionIgnoresProfile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PSI_CODING_AGENT_DIR", dir)
	writeAppFile(t, filepath.Join(dir, "settings.json"), `{"language":"zh"}`)
	err := Run([]string{"-ns", "--mode=worker"}, "test")
	if err == nil || err.Error() != "--mode worker accepts only --mode, not --ns" {
		t.Fatalf("worker rejection used profile settings: %v", err)
	}
}

func decodeSubagentOutput(t *testing.T, out []byte) ([]subagentFrame, error) {
	t.Helper()
	var frames []subagentFrame
	reader := bufio.NewReader(bytes.NewReader(out))
	for {
		line, err := readSubagentLine(reader, subagentMaxFrameBytes)
		if errors.Is(err, io.EOF) {
			return frames, nil
		}
		if err != nil {
			return frames, err
		}
		frame, err := decodeSubagentChildFrame(line)
		if err != nil {
			return frames, err
		}
		frames = append(frames, frame)
	}
}

func runSubagentWorkerRawInput(t *testing.T, raw []byte) ([]subagentFrame, error) {
	t.Helper()
	var out bytes.Buffer
	workerErr := runSubagentWorker(&rpcTransport{in: bytes.NewReader(raw), out: &out})
	frames, decodeErr := decodeSubagentOutput(t, out.Bytes())
	if decodeErr != nil {
		t.Fatalf("decode worker output: %v", decodeErr)
	}
	return frames, workerErr
}

func TestSubagentWorkerDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in, parent := io.Pipe()
		defer parent.Close()
		var out subagentDelayedAcceptance
		start := subagentTestStart("http://127.0.0.1:1/v1", "worker-expiry", 1000)
		encoded := mustEncode(t, start)
		go func() { _, _ = parent.Write(encoded) }()
		err := runSubagentWorker(&rpcTransport{in: in, out: &out, interruptIn: func() { _ = in.Close() }})
		if err == nil || err.Error() != "worker deadline exceeded" {
			t.Fatalf("expired worker error = %v", err)
		}
		frames, err := decodeSubagentOutput(t, out.Bytes())
		if err != nil || len(frames) != 3 || frames[2].Type != subagentFrameFinal || frames[2].Status != subagentStatusFailed || frames[2].Error != "worker deadline exceeded" {
			t.Fatalf("expired worker frames = %+v, %v", frames, err)
		}
	})
}

// Delay the accepted frame using the test's fake clock. Setup time must count
// toward the deadline even if no provider request has started yet.
type subagentDelayedAcceptance struct{ bytes.Buffer }

func (w *subagentDelayedAcceptance) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte(`{"type":"accepted",`)) {
		<-time.After(2 * time.Second)
	}
	return w.Buffer.Write(p)
}

func TestSubagentWorkerStartupExpiryInterruptsInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in, parent := io.Pipe()
		defer parent.Close()
		var out bytes.Buffer
		err := runSubagentWorker(&rpcTransport{in: in, out: &out, interruptIn: func() { _ = in.Close() }})
		if err == nil || err.Error() != "worker startup deadline exceeded" {
			t.Fatalf("startup expiry error = %v", err)
		}
		if _, err := io.WriteString(parent, "late start"); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("parent write after startup expiry = %v, want closed pipe", err)
		}
		frames, err := decodeSubagentOutput(t, out.Bytes())
		if err != nil || len(frames) != 1 || frames[0].Type != subagentFrameReady {
			t.Fatalf("startup expiry frames = %+v, %v", frames, err)
		}
	})
}

func TestSubagentWorkerRejectsUnboundedOutput(t *testing.T) {
	var out subagentUnsupportedDeadlineWriter
	err := runSubagentWorker(&rpcTransport{in: strings.NewReader(""), out: &out})
	if !errors.Is(err, os.ErrNoDeadline) || out.Len() != 0 {
		t.Fatalf("worker with unavailable deadline returned %v and wrote %d bytes", err, out.Len())
	}
}

type subagentUnsupportedDeadlineWriter struct{ bytes.Buffer }

func (*subagentUnsupportedDeadlineWriter) SetWriteDeadline(time.Time) error { return os.ErrNoDeadline }

func TestSubagentWorkerCorruptInput(t *testing.T) {
	valid := subagentTestStart("http://127.0.0.1:1/v1", "worker-corrupt", 1000)
	validLine := string(mustEncode(t, valid))
	cases := []struct {
		name, input, want string
	}{
		{"empty input", "", "worker input closed before start"},
		{"incomplete line", strings.TrimSuffix(validLine, "\n"), "input stream ended inside a frame"},
		{"oversize line", strings.Repeat("a", subagentMaxFrameBytes) + "\n", "input frame exceeds limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frames, err := runSubagentWorkerRawInput(t, []byte(tc.input))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("corrupt worker input returned %v, want %q", err, tc.want)
			}
			if len(frames) != 1 || frames[0].Type != subagentFrameReady {
				t.Fatalf("corrupt input frames = %+v", frames)
			}
		})
	}
}
