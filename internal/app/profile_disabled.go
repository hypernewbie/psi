//go:build !profile

package app

import "io"

func (*runProfile) heap(io.Writer) {}

const profileHelp = ""
const profileHelpChinese = ""

type runProfile struct{}

func startProfile(string, bool) *runProfile { return nil }
func (*runProfile) stop()                   {}
