//go:build !profile

package app

const profileHelp = ""

type runProfile struct{}

func startProfile(string, bool) *runProfile { return nil }
func (*runProfile) stop()                   {}
