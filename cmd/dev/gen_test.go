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
	if code := run([]string{"gen"}, io.Discard, &stderr, fixtureProtoc(t)); code != 0 {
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

func TestGenVerifyComparesCompilerOutputWithoutPublishing(t *testing.T) {
	target := bridgeProtobufTarget
	for _, changed := range []string{"", target.bindings[0], target.bindings[1], target.stamp} {
		name := "matches"
		if changed != "" {
			name = "changed " + filepath.Base(changed)
		}
		t.Run(name, func(t *testing.T) {
			root := enterFakeCheckout(t)
			if changed == target.stamp {
				writeCheckoutFile(t, root, changed, "stale stamp\n")
			} else if changed != "" {
				// Recompute the stamp so only real generation can detect the edit.
				writeCheckoutFile(t, root, changed, "package pibridgepb\n// manual edit\n")
				stamp, err := target.checkoutStamp(root)
				if err != nil {
					t.Fatal(err)
				}
				writeCheckoutFile(t, root, target.stamp, stamp)
				if verifyBindings(root, target, io.Discard) != 0 {
					t.Fatal("fixture must pass the stamp check")
				}
			}

			before := bridgeFileContents(t, root)
			called := false
			runner := func(executable string, args []string, _ io.Writer) error {
				called = true
				output := protocOutput(t, executable, args)
				for _, path := range target.bindings {
					writeCheckoutFile(t, output, filepath.Base(path), "package pibridgepb\n")
				}
				return nil
			}
			var stderr bytes.Buffer
			code := run([]string{"gen", "--verify"}, io.Discard, &stderr, runner)
			if !called {
				t.Fatal("verification skipped protoc")
			}
			if changed == "" {
				if code != 0 {
					t.Fatalf("verification failed: %s", stderr.String())
				}
			} else if code != 1 || !strings.Contains(stderr.String(), changed) || !strings.Contains(stderr.String(), "go tool dev gen") {
				t.Fatalf("exit = %d, stderr %q; want failure naming %s and the repair command", code, stderr.String(), changed)
			}
			assertBridgeFilesUnchanged(t, root, before)
		})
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
		{"stamp path occupied", "bridge.stamp", func(t *testing.T, _, output string) error {
			path := bridgeProtobufTarget.bindings[1]
			writeCheckoutFile(t, output, filepath.Base(path), generatedFixtureBinding(path))
			// Only dev owns this path. A compiler output here could be a link.
			writeCheckoutFile(t, output, "bridge.stamp", "unexpected output\n")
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
			before := bridgeFileContents(t, root)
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
			assertBridgeFilesUnchanged(t, root, before)
		})
	}
}

func TestGenChecksAllDestinationsBeforeReplacingBindings(t *testing.T) {
	target := bridgeProtobufTarget
	for _, blocked := range []string{target.bindings[1], target.stamp} {
		t.Run(filepath.Base(blocked), func(t *testing.T) {
			root := enterFakeCheckout(t)
			before := bridgeFileContents(t, root)
			delete(before, blocked)
			blockedPath := filepath.Join(root, blocked)
			if err := os.Remove(blockedPath); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(blockedPath, 0o755); err != nil {
				t.Fatal(err)
			}
			runner := fixtureProtoc(t)
			var stderr bytes.Buffer
			if code := run([]string{"gen"}, io.Discard, &stderr, runner); code != 1 || !strings.Contains(stderr.String(), filepath.Base(blocked)) {
				t.Fatalf("gen exit = %d, stderr %q; want failure naming %s", code, stderr.String(), blocked)
			}
			assertBridgeFilesUnchanged(t, root, before)
			if err := os.Remove(blockedPath); err != nil {
				t.Fatal(err)
			}
			stderr.Reset()
			if code := run([]string{"gen"}, io.Discard, &stderr, runner); code != 0 {
				t.Fatalf("gen failed after clearing the destination: exit = %d, stderr %q", code, stderr.String())
			}
			if stale, err := target.stale(root); err != nil || stale {
				t.Fatalf("recovered bindings are not current: stale = %t, error = %v", stale, err)
			}
		})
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
				protoc := fixtureProtoc(t)
				var calls []string
				runner := func(executable string, args []string, stdout io.Writer) error {
					calls = append(calls, executable)
					if executable == "protoc" {
						if fail {
							return &exec.Error{Name: "protoc", Err: exec.ErrNotFound}
						}
						return protoc(executable, args, stdout)
					}
					if executable == "go" {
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

func fixtureProtoc(t *testing.T) commandRunner {
	return func(executable string, args []string, _ io.Writer) error {
		output := protocOutput(t, executable, args)
		for _, path := range bridgeProtobufTarget.bindings {
			// Like protoc, the fake requires the output directory to exist.
			if err := os.WriteFile(filepath.Join(output, filepath.Base(path)), []byte(generatedFixtureBinding(path)), 0o644); err != nil {
				return err
			}
		}
		return nil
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

func bridgeFileContents(t *testing.T, root string) map[string]string {
	t.Helper()
	target := bridgeProtobufTarget
	files := map[string]string{target.stamp: readCheckoutFile(t, root, target.stamp)}
	for _, path := range target.bindings {
		files[path] = readCheckoutFile(t, root, path)
	}
	return files
}

func assertBridgeFilesUnchanged(t *testing.T, root string, before map[string]string) {
	t.Helper()
	for path, contents := range before {
		if readCheckoutFile(t, root, path) != contents {
			t.Errorf("unexpected change to %s", path)
		}
	}
}

func readCheckoutFile(t *testing.T, root, name string) string {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}
