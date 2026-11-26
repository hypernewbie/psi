package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type recordedCall struct {
	executable string
	arguments  []string
}

// recordingRunner appends every child call and fails the named executable.
func recordingRunner(calls *[]recordedCall, failingExecutable string) commandRunner {
	return func(executable string, arguments []string, _ io.Writer) error {
		*calls = append(*calls, recordedCall{executable: executable, arguments: arguments})
		if executable == failingExecutable {
			return errors.New("simulated failure")
		}
		return nil
	}
}

func TestGenRunsProtocWithSourceRelativeOutput(t *testing.T) {
	root := enterFakeCheckout(t)

	var stdout, stderr bytes.Buffer
	var calls []recordedCall
	code := run([]string{"gen"}, &stdout, &stderr, recordingRunner(&calls, ""))
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("run(gen) = %d, stderr %q", code, stderr.String())
	}

	want := []recordedCall{{
		executable: "protoc",
		arguments: []string{
			"-I", "internal/pibridge/proto",
			"--go_out=paths=source_relative:internal/pibridge/pb",
			"--go-grpc_out=paths=source_relative:internal/pibridge/pb",
			"bridge.proto",
		},
	}}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("child calls = %#v, want %#v", calls, want)
	}
	// A successful generation records the digests for the next build.
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(bridgeProtobufTarget.stamp))); err != nil {
		t.Fatalf("gen did not write the stamp: %v", err)
	}
}

func TestBuildRegeneratesBindingsWhenTheContractChanges(t *testing.T) {
	root := enterFakeCheckout(t)
	appendToCheckoutFile(t, root, bridgeProtobufTarget.contract, "\n// copied from a newer contract revision\n")

	var stdout, stderr bytes.Buffer
	var calls []recordedCall
	code := run([]string{"build"}, &stdout, &stderr, recordingRunner(&calls, ""))
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("run(build) = %d, stderr %q", code, stderr.String())
	}

	if len(calls) != 2 {
		t.Fatalf("child calls = %#v, want protoc then go build", calls)
	}
	if calls[0].executable != "protoc" {
		t.Fatalf("first child = %q, want protoc", calls[0].executable)
	}
	wantBuild := recordedCall{executable: "go", arguments: []string{"build", "."}}
	if !reflect.DeepEqual(calls[1], wantBuild) {
		t.Fatalf("second child = %#v, want %#v", calls[1], wantBuild)
	}
	if !strings.Contains(stdout.String(), "regenerating") {
		t.Fatalf("stdout = %q, want a regeneration notice", stdout.String())
	}
}

func TestBuildLeavesMatchingBindingsAlone(t *testing.T) {
	enterFakeCheckout(t)

	var stdout, stderr bytes.Buffer
	var calls []recordedCall
	code := run([]string{"build"}, &stdout, &stderr, recordingRunner(&calls, ""))
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("run(build) = %d, stderr %q", code, stderr.String())
	}

	want := []recordedCall{{executable: "go", arguments: []string{"build", "."}}}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("child calls = %#v, want %#v: matching bindings must not need protoc", calls, want)
	}
}

func TestGenReportsMissingProtobufTools(t *testing.T) {
	root := enterFakeCheckout(t)
	stampPath := filepath.Join(root, filepath.FromSlash(bridgeProtobufTarget.stamp))
	stampBefore, err := os.ReadFile(stampPath)
	if err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	var calls []recordedCall
	code := run([]string{"gen"}, &stdout, &stderr, recordingRunner(&calls, "protoc"))
	if code != 1 {
		t.Fatalf("run(gen) = %d, want 1", code)
	}
	for _, tool := range []string{"protoc", "protoc-gen-go", "protoc-gen-go-grpc"} {
		if !strings.Contains(stderr.String(), tool) {
			t.Fatalf("stderr = %q, want %q named", stderr.String(), tool)
		}
	}
	// A failed generation must not claim the old bindings are current.
	stampAfter, err := os.ReadFile(stampPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stampBefore, stampAfter) {
		t.Fatalf("failed gen rewrote the stamp: %q, want %q", stampAfter, stampBefore)
	}
}

func TestBuildStopsWhenStaleBindingsCannotBeRegenerated(t *testing.T) {
	root := enterFakeCheckout(t)
	appendToCheckoutFile(t, root, bridgeProtobufTarget.contract, "\n// copied from a newer contract revision\n")

	var stdout, stderr bytes.Buffer
	var calls []recordedCall
	code := run([]string{"build"}, &stdout, &stderr, recordingRunner(&calls, "protoc"))
	if code != 1 {
		t.Fatalf("run(build) = %d, want 1", code)
	}
	for _, call := range calls {
		if call.executable == "go" {
			t.Fatalf("build compiled with stale bindings: %#v", calls)
		}
	}
}

func TestStaleDetectsEditedBinding(t *testing.T) {
	root := enterFakeCheckout(t)
	appendToCheckoutFile(t, root, bridgeProtobufTarget.bindings[0], "// hand edit\n")

	stale, err := bridgeProtobufTarget.stale(root)
	if err != nil || !stale {
		t.Fatalf("stale() = %t, %v; want true, nil after editing a binding", stale, err)
	}
}

func TestStaleDetectsMissingStamp(t *testing.T) {
	root := enterFakeCheckout(t)
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(bridgeProtobufTarget.stamp))); err != nil {
		t.Fatal(err)
	}

	stale, err := bridgeProtobufTarget.stale(root)
	if err != nil || !stale {
		t.Fatalf("stale() = %t, %v; want true, nil without a stamp", stale, err)
	}
}

func appendToCheckoutFile(t *testing.T, root, name, addition string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(contents, addition...), 0o600); err != nil {
		t.Fatal(err)
	}
}
