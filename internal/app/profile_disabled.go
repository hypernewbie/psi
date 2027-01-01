//go:build !profile

package app

import (
	"flag"
	"io"
)

func (*runProfile) heap(io.Writer) {}

const profileHelp = ""
const profileHelpChinese = ""

type runProfile struct{}

func registerProfileFlag(*flag.FlagSet, *Options)   {}
func startProfile(string, bool, string) *runProfile { return nil }
func (*runProfile) stop()                           {}
