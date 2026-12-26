package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

type protobufTarget struct {
	contract string
	output   string
	stamp    string
	bindings []string
}

var bridgeProtobufTarget = protobufTarget{
	contract: "internal/pibridge/proto/bridge.proto",
	output:   "internal/pibridge/pb",
	stamp:    "internal/pibridge/proto/bridge.stamp",
	bindings: []string{
		"internal/pibridge/pb/bridge.pb.go",
		"internal/pibridge/pb/bridge_grpc.pb.go",
	},
}

// stampText uses checkout-relative names even when hashing staged bindings.
func (target protobufTarget) stampText(contract []byte, bindingsDir string) (string, error) {
	var text strings.Builder
	text.WriteString("# Regenerate with: go tool dev gen\n")
	fmt.Fprintf(&text, "sha256 %s %x\n", target.contract, sha256.Sum256(contract))
	for _, name := range target.bindings {
		contents, err := os.ReadFile(filepath.Join(bindingsDir, filepath.Base(name)))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&text, "sha256 %s %x\n", name, sha256.Sum256(contents))
	}
	return text.String(), nil
}

func (target protobufTarget) checkoutStamp(root string) (string, error) {
	contract, err := os.ReadFile(filepath.Join(root, target.contract))
	if err != nil {
		return "", err
	}
	return target.stampText(contract, filepath.Join(root, target.output))
}

// Publish the stamp last. If a rename fails midway, the previous stamp
// can still detect a partial update on the next command.
func (target protobufTarget) outputs() []string {
	return slices.Concat(target.bindings, []string{target.stamp})
}

// Check every destination before the first rename. A blocked stamp must
// not leave the checkout with new bindings and the previous stamp.
func (target protobufTarget) checkDestinations(root string) error {
	for _, name := range target.outputs() {
		info, err := os.Lstat(filepath.Join(root, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue // Generation can restore a missing file.
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("protobuf destination %s is not a regular file", name)
		}
	}
	return nil
}

// Timestamps are deliberately ignored: a fresh checkout does not order the
// files by when they were generated.
func (target protobufTarget) stale(root string) (bool, error) {
	// Do not try to read a pipe or follow a link in place of an output.
	if err := target.checkDestinations(root); err != nil {
		return false, err
	}
	recorded, err := os.ReadFile(filepath.Join(root, target.stamp))
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	current, err := target.checkoutStamp(root)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return string(recorded) != current, nil
}

func runGenTarget(root string, target protobufTarget, verifyOnly bool, stdout, stderr io.Writer, runner commandRunner) int {
	contractPath := filepath.Join(root, target.contract)
	contract, err := os.ReadFile(contractPath)
	if err != nil {
		fmt.Fprintf(stderr, "dev: read protobuf contract: %v\n", err)
		return 1
	}

	// The bridge schema is standalone. Generate from a private snapshot so
	// protoc cannot read a different revision than the one we stamp.
	stageParent := filepath.Dir(target.output)
	stage, err := os.MkdirTemp(filepath.Join(root, stageParent), ".protobuf-")
	if err != nil {
		fmt.Fprintf(stderr, "dev: stage protobuf generation: %v\n", err)
		return 1
	}
	defer os.RemoveAll(stage)
	source := filepath.Base(target.contract)
	if err := os.WriteFile(filepath.Join(stage, source), contract, 0o644); err != nil {
		fmt.Fprintf(stderr, "dev: stage protobuf contract: %v\n", err)
		return 1
	}
	// Protoc runs from the checkout root. Keep output source-relative because
	// the schema's go_package points to the upstream module.
	stageArg := filepath.ToSlash(filepath.Join(stageParent, filepath.Base(stage)))
	args := []string{
		"-I", stageArg,
		"--go_out=paths=source_relative:" + stageArg,
		"--go-grpc_out=paths=source_relative:" + stageArg,
		source,
	}
	fmt.Fprintf(stdout, "Generating %s bindings...\n", target.output)
	if err := runner("protoc", args, stdout); err != nil {
		fmt.Fprintf(stderr, "dev: protoc failed for %s: %v\n", target.contract, err)
		if errors.Is(err, exec.ErrNotFound) {
			fmt.Fprintln(stderr, "dev: protobuf generation requires protoc, protoc-gen-go, and protoc-gen-go-grpc on PATH; see docs/bridge.md.")
		}
		return commandExitCode(err)
	}
	if err := target.finishGeneration(root, stage, contract, verifyOnly); err != nil {
		fmt.Fprintf(stderr, "dev: protobuf generation: %v\n", err)
		return 1
	}
	return 0
}

func (target protobufTarget) finishGeneration(root, stage string, contract []byte, verifyOnly bool) error {
	for _, name := range target.bindings {
		path := filepath.Join(stage, filepath.Base(name))
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("inspect generated binding: %w", err)
		}
		// A generated binding must be a file we can move, not a link
		// whose target may change when it leaves the staging directory.
		if !info.Mode().IsRegular() {
			return fmt.Errorf("generated binding %s is not a regular file", name)
		}
		if info.Size() == 0 {
			return fmt.Errorf("generated binding %s is empty", name)
		}
	}
	stamp, err := target.stampText(contract, stage)
	if err != nil {
		return fmt.Errorf("read generated bindings: %w", err)
	}
	// The compiler must not supply the stamp or a link to another file.
	stagedStamp := filepath.Join(stage, filepath.Base(target.stamp))
	file, err := os.OpenFile(stagedStamp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(stamp)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	current, err := os.ReadFile(filepath.Join(root, target.contract))
	if err != nil {
		return err
	}
	if !bytes.Equal(current, contract) {
		return fmt.Errorf("%s changed during generation; rerun go tool dev gen", target.contract)
	}
	if err := target.checkDestinations(root); err != nil {
		return err
	}
	if verifyOnly {
		// A hand-edited binding can have a matching stamp. Compare the
		// actual compiler output before accepting the stamp.
		for _, name := range target.outputs() {
			if err := compareStagedFile(root, stage, name); err != nil {
				return err
			}
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Join(root, target.output), 0o755); err != nil {
		return err
	}
	for _, name := range target.outputs() {
		if err := os.Rename(filepath.Join(stage, filepath.Base(name)), filepath.Join(root, name)); err != nil {
			return err
		}
	}
	return nil
}

func compareStagedFile(root, stage, name string) error {
	generated, err := os.ReadFile(filepath.Join(stage, filepath.Base(name)))
	if err != nil {
		return err
	}
	current, err := os.ReadFile(filepath.Join(root, name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err != nil || !bytes.Equal(current, generated) {
		return fmt.Errorf("%s is missing or differs from generated output; run go tool dev gen", name)
	}
	return nil
}

func refreshBindings(root string, target protobufTarget, stdout, stderr io.Writer, runner commandRunner) int {
	stale, err := target.stale(root)
	if err != nil {
		fmt.Fprintf(stderr, "dev: protobuf binding check failed: %v\n", err)
		return 1
	}
	if !stale {
		return 0
	}

	fmt.Fprintf(stdout, "%s or its bindings do not match %s; regenerating the bindings first.\n", target.contract, target.stamp)
	return runGenTarget(root, target, false, stdout, stderr, runner)
}

func verifyBindings(root string, target protobufTarget, stderr io.Writer) int {
	stale, err := target.stale(root)
	if err != nil {
		fmt.Fprintf(stderr, "dev: protobuf binding check failed: %v\n", err)
		return 1
	}
	if !stale {
		return 0
	}

	fmt.Fprintf(stderr, "dev: %s or its bindings do not match %s.\n", target.contract, target.stamp)
	fmt.Fprintln(stderr, "dev: run go tool dev gen and commit the regenerated bindings with the stamp.")
	return 1
}
