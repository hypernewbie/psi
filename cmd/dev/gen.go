package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// protobufTarget is one committed protobuf contract and the Go bindings
// generated from it. The bindings and a stamp file are committed so a normal
// build needs no protobuf toolchain, and generation runs only when the
// contract or a binding stops matching the stamp.
type protobufTarget struct {
	contract string   // contract source, relative to the checkout root
	source   string   // contract name under the include root, as protoc resolves it
	include  string   // protoc -I directory: the contract's import root
	output   string   // directory that receives the generated bindings
	stamp    string   // committed record of the digests the last generation produced
	bindings []string // committed bindings produced from the contract
}

var bridgeProtobufTarget = protobufTarget{
	contract: "internal/pibridge/proto/bridge.proto",
	source:   "bridge.proto",
	include:  "internal/pibridge/proto",
	output:   "internal/pibridge/pb",
	stamp:    "internal/pibridge/proto/bridge.stamp",
	bindings: []string{
		"internal/pibridge/pb/bridge.pb.go",
		"internal/pibridge/pb/bridge_grpc.pb.go",
	},
}

// protocArguments keeps protoc in source-relative mode. The contract's
// go_package option names Phi's module, not this one, so module mode would
// resolve the output against the wrong import path.
func (target protobufTarget) protocArguments() []string {
	return []string{
		"-I", target.include,
		"--go_out=paths=source_relative:" + target.output,
		"--go-grpc_out=paths=source_relative:" + target.output,
		target.source,
	}
}

// stampedFiles lists every file the stamp records: the contract that was
// copied in, and the bindings generated from it.
func (target protobufTarget) stampedFiles() []string {
	return append([]string{target.contract}, target.bindings...)
}

// stampText renders the digests of the files as they are on disk now.
func (target protobufTarget) stampText() (string, error) {
	var text strings.Builder
	text.WriteString("# Regenerate with: go tool dev gen\n")
	for _, name := range target.stampedFiles() {
		digest, err := fileDigest(name)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&text, "sha256 %s %s\n", filepath.ToSlash(name), digest)
	}
	return text.String(), nil
}

func fileDigest(name string) (string, error) {
	contents, err := os.ReadFile(name)
	if err != nil {
		return "", err
	}
	// Generated bindings are large, but one digest is cheap next to a build.
	sum := sha256.Sum256(contents)
	return hex.EncodeToString(sum[:]), nil
}

// writeStamp records the contract and binding digests produced by a
// generation, so later builds can compare without needing protoc.
func (target protobufTarget) writeStamp() error {
	text, err := target.stampText()
	if err != nil {
		return err
	}
	return os.WriteFile(target.stamp, []byte(text), 0o644)
}

// stale reports whether generation is required: a file the stamp records is
// missing, or a recorded digest no longer matches. Timestamps are deliberately
// ignored because a fresh checkout does not order the files reliably.
func (target protobufTarget) stale() (bool, error) {
	recorded, err := os.ReadFile(target.stamp)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", target.stamp, err)
	}

	current, err := target.stampText()
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read a stamped file: %w", err)
	}
	return string(recorded) != current, nil
}

func runGenTarget(target protobufTarget, stdout, stderr io.Writer, runner commandRunner) int {
	fmt.Fprintf(stdout, "Generating %s bindings...\n", target.output)
	if err := runner("protoc", target.protocArguments(), stdout); err != nil {
		fmt.Fprintf(stderr, "dev: protoc failed: %v\n", err)
		// Leave the previous stamp in place: the bindings are still the ones
		// it describes, so the next build retries the generation.
		fmt.Fprintln(stderr, generationToolHint)
		return commandExitCode(err)
	}
	if err := target.writeStamp(); err != nil {
		fmt.Fprintf(stderr, "dev: write %s failed: %v\n", target.stamp, err)
		return 1
	}
	return 0
}

// refreshBindings regenerates bindings that no longer match the committed
// stamp, and does nothing when they still match.
func refreshBindings(target protobufTarget, stdout, stderr io.Writer, runner commandRunner) int {
	stale, err := target.stale()
	if err != nil {
		fmt.Fprintf(stderr, "dev: protobuf binding check failed: %v\n", err)
		return 1
	}
	if !stale {
		return 0
	}

	fmt.Fprintf(stdout, "%s no longer matches %s; regenerating the bindings first.\n", target.contract, target.stamp)
	return runGenTarget(target, stdout, stderr, runner)
}

const generationToolHint = "dev: protobuf generation requires protoc, protoc-gen-go, and protoc-gen-go-grpc on PATH; see docs/bridge.md."
