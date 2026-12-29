//go:build profile

package terminal

var profileCommands = []CommandSpec{
	{Name: "heap", Description: "Save a heap profile (pauses for garbage collection)"},
}
