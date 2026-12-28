package main

import (
	"slices"
	"testing"
)

func TestExecChildEnvPreservesWindowsPath(t *testing.T) {
	// Windows commonly supplies Path rather than PATH. Keep the original
	// entry, but do not pass other variables that share its prefix.
	env := []string{`Path=C:\Program Files\Tools;C:\Windows\System32`, "PATHEXT=.EXE", "LANG=en"}
	limits := resolveExecLimits(&execSettings{PassEnv: []string{"LANG"}})
	if got, want := execChildEnv(env, limits), []string{env[0], env[2]}; !slices.Equal(got, want) {
		t.Fatalf("child environment = %q, want %q", got, want)
	}
}
