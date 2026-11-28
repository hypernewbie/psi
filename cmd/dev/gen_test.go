package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestGenRecreatesMissingBindingsDirectory(t *testing.T) {
	root := enterFakeCheckout(t)
	if err := os.RemoveAll(filepath.Join(root, bridgeProtobufTarget.output)); err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	runner := func(executable string, args []string, _ io.Writer) error {
		output := protocOutput(t, executable, args)
		for _, path := range bridgeProtobufTarget.bindings {
			// Like protoc, the fake requires the output directory to exist.
			if err := os.WriteFile(filepath.Join(output, filepath.Base(path)), []byte(generatedFixtureBinding(path)), 0o644); err != nil {
				return err
			}
		}
		return nil
	}
	if code := run([]string{"gen"}, io.Discard, &stderr, runner); code != 0 {
		t.Fatalf("gen exit = %d, stderr %q", code, stderr.String())
	}
	for _, path := range bridgeProtobufTarget.bindings {
		if got := readCheckoutFile(t, root, path); got != generatedFixtureBinding(path) {
			t.Errorf("gen did not publish %s: %q", path, got)
		}
	}
	if stale, err := bridgeProtobufTarget.stale(root); err != nil || stale {
		t.Fatalf("regenerated bindings are not current: stale = %t, error = %v", stale, err)
	}
}

func TestGenPreservesBindingsAndStampWhenGenerationCannotFinish(t *testing.T) {
	for _, test := range []struct {
		name      string
		wantError string
		finish    func(*testing.T, string, string) error
	}{
		{"compiler failed", "protoc failed", func(_ *testing.T, _, _ string) error {
			return errors.New("compiler failed after writing an output")
		}},
		{"output omitted", "bridge_grpc.pb.go", func(_ *testing.T, _, _ string) error {
			return nil
		}},
		{"output empty", "bridge_grpc.pb.go is empty", func(t *testing.T, _, output string) error {
			writeCheckoutFile(t, output, "bridge_grpc.pb.go", "")
			return nil
		}},
		{"contract edited", "changed during generation", func(t *testing.T, root, output string) error {
			path := bridgeProtobufTarget.bindings[1]
			writeCheckoutFile(t, output, filepath.Base(path), generatedFixtureBinding(path))
			writeCheckoutFile(t, root, bridgeProtobufTarget.contract, "syntax = \"proto3\";\n// changed during generation\n")
			return nil
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := enterFakeCheckout(t)
			stamp := readCheckoutFile(t, root, bridgeProtobufTarget.stamp)
			var stderr bytes.Buffer
			runner := func(executable string, args []string, _ io.Writer) error {
				output := protocOutput(t, executable, args)
				path := bridgeProtobufTarget.bindings[0]
				writeCheckoutFile(t, output, filepath.Base(path), generatedFixtureBinding(path))
				return test.finish(t, root, output)
			}
			if code := run([]string{"gen"}, io.Discard, &stderr, runner); code != 1 || !strings.Contains(stderr.String(), test.wantError) {
				t.Fatalf("gen exit = %d, stderr %q; want failure mentioning %q", code, stderr.String(), test.wantError)
			}
			for _, path := range bridgeProtobufTarget.bindings {
				if got := readCheckoutFile(t, root, path); got != "package pibridgepb\n" {
					t.Errorf("failed generation changed %s: %q", path, got)
				}
			}
			if got := readCheckoutFile(t, root, bridgeProtobufTarget.stamp); got != stamp {
				t.Error("failed generation changed the stamp")
			}
		})
	}
}

func TestGenLeavesStampUnchangedIfReplacingABindingFails(t *testing.T) {
	root := enterFakeCheckout(t)
	stamp := readCheckoutFile(t, root, bridgeProtobufTarget.stamp)
	blockedPath := filepath.Join(root, bridgeProtobufTarget.bindings[1])
	if err := os.Remove(blockedPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blockedPath, 0o755); err != nil {
		t.Fatal(err)
	}
	runner := func(executable string, args []string, _ io.Writer) error {
		output := protocOutput(t, executable, args)
		for _, path := range bridgeProtobufTarget.bindings {
			writeCheckoutFile(t, output, filepath.Base(path), generatedFixtureBinding(path))
		}
		return nil
	}

	var stderr bytes.Buffer
	if code := run([]string{"gen"}, io.Discard, &stderr, runner); code != 1 || !strings.Contains(stderr.String(), filepath.Base(blockedPath)) {
		t.Fatalf("gen exit = %d, stderr %q; want replacement failure", code, stderr.String())
	}
	if got := readCheckoutFile(t, root, bridgeProtobufTarget.stamp); got != stamp {
		t.Fatal("gen updated the stamp after a partial publication")
	}
	if err := os.Remove(blockedPath); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := run([]string{"gen"}, io.Discard, &stderr, runner); code != 0 {
		t.Fatalf("gen could not recover after clearing the destination: exit = %d, stderr %q", code, stderr.String())
	}
	if stale, err := bridgeProtobufTarget.stale(root); err != nil || stale {
		t.Fatalf("recovered bindings are not current: stale = %t, error = %v", stale, err)
	}
}

func TestCompilingCommandsRefreshBindingsBeforeGo(t *testing.T) {
	for _, command := range []string{"build", "run", "install"} {
		for _, fail := range []bool{false, true} {
			name := command + "/success"
			if fail {
				name = command + "/generator unavailable"
			}
			t.Run(name, func(t *testing.T) {
				root := enterFakeCheckout(t)
				writeCheckoutFile(t, root, bridgeProtobufTarget.contract, "syntax = \"proto3\";\n// changed before generation\n")

				var stderr bytes.Buffer
				var calls []string
				runner := func(executable string, args []string, _ io.Writer) error {
					calls = append(calls, executable)
					if executable == "protoc" {
						if fail {
							return &exec.Error{Name: "protoc", Err: exec.ErrNotFound}
						}
						output := protocOutput(t, executable, args)
						for _, path := range bridgeProtobufTarget.bindings {
							writeCheckoutFile(t, output, filepath.Base(path), generatedFixtureBinding(path))
						}
					} else if executable == "go" {
						if stale, err := bridgeProtobufTarget.stale(root); err != nil || stale {
							t.Fatalf("Go started before generation was published: stale = %t, error = %v", stale, err)
						}
					}
					return nil
				}
				code := run([]string{command}, io.Discard, &stderr, runner)
				if fail {
					if code != 1 || !reflect.DeepEqual(calls, []string{"protoc"}) || !strings.Contains(stderr.String(), "on PATH") {
						t.Fatalf("%s exit = %d, calls %q, stderr %q; want tool hint and no Go invocation", command, code, calls, stderr.String())
					}
				} else if code != 0 || !reflect.DeepEqual(calls, []string{"protoc", "go"}) {
					t.Fatalf("%s exit = %d, calls %q, stderr %q; want protoc before Go", command, code, calls, stderr.String())
				}
			})
		}
	}
}

func protocOutput(t *testing.T, executable string, args []string) string {
	t.Helper()
	const goOut = "--go_out=paths=source_relative:"
	const grpcOut = "--go-grpc_out=paths=source_relative:"
	if executable != "protoc" || len(args) != 5 || args[0] != "-I" || args[4] != "bridge.proto" {
		t.Fatalf("unexpected generator command: %s %q", executable, args)
	}
	output, ok := strings.CutPrefix(args[2], goOut)
	if !ok || args[3] != grpcOut+output {
		t.Fatalf("expected both plugins to write source-relative output to the same directory, got %q", args)
	}
	return output
}

func generatedFixtureBinding(path string) string {
	return "// generated " + filepath.Base(path) + "\npackage pibridgepb\n"
}

func readCheckoutFile(t *testing.T, root, name string) string {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}
