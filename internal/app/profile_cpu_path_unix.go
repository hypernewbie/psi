//go:build !windows

package app

func validateNativeCPUProfilePath(string) error { return nil }
