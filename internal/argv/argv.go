// Package argv parses interspersed command-line options and positional
// arguments before Go's flag.FlagSet assigns option values.
package argv

import (
	"flag"
	"fmt"
	"strings"
)

// Rules configures option syntax beyond the definitions registered on a
// flag.FlagSet.
type Rules struct {
	// Optional maps a registered option name to a predicate for its separate
	// operand. A bare double-dash option consumes the next token only if it is
	// not -- and the predicate accepts it. Otherwise the option receives an
	// empty operand.
	// Bare single-dash forms are rejected. Inline =value operands pass through
	// unchanged.
	Optional map[string]func(next string) bool
	// LongOnly accepts only double-dash options. It is used for commands
	// whose documented options never take a single-dash spelling.
	LongOnly bool
}

// Remainder holds the non-option portions of the arguments.
type Remainder struct {
	// Positionals are the non-option tokens before --, in input order.
	Positionals []string
	// Tail is the raw token slice after the first --, or nil when absent.
	Tail []string
	// HasDash reports that -- occurred, including when Tail is empty.
	HasDash bool
}

// Parse separates options and their operands from positional arguments in one
// scan, then assigns option values with fs.Parse. Scanning stops at the first
// --, whose tail is returned without interpretation. Parse never mutates the
// input slice. The caller owns fs output and error formatting.
func Parse(fs *flag.FlagSet, args []string, rules Rules) (Remainder, error) {
	var remainder Remainder
	options := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			remainder.HasDash = true
			remainder.Tail = args[i+1:]
			break
		}
		if !strings.HasPrefix(arg, "-") {
			remainder.Positionals = append(remainder.Positionals, arg)
			continue
		}
		if arg == "-" {
			return Remainder{}, fmt.Errorf(`lone "-" is not a valid option`)
		}

		hyphens := leadingHyphens(arg)
		if hyphens > 2 {
			return Remainder{}, fmt.Errorf("malformed option")
		}
		if rules.LongOnly && hyphens != 2 {
			return Remainder{}, fmt.Errorf("single-dash options are not accepted")
		}
		name, _, hasInline := strings.Cut(arg[hyphens:], "=")
		if name == "" {
			return Remainder{}, fmt.Errorf("malformed option")
		}
		definition := fs.Lookup(name)
		if definition == nil {
			return Remainder{}, fmt.Errorf("unknown option %s", optionSpelling(hyphens, name))
		}

		// Boolean flags take no separate operand, but keep inline values.
		if boolFlag, ok := definition.Value.(interface{ IsBoolFlag() bool }); ok && boolFlag.IsBoolFlag() {
			options = append(options, arg)
			continue
		}
		if hasInline {
			options = append(options, arg)
			continue
		}

		if acceptsNext, optional := rules.Optional[name]; optional {
			if hyphens != 2 {
				return Remainder{}, fmt.Errorf("flag %s needs an explicit =value or --%s", optionSpelling(hyphens, name), name)
			}
			options = append(options, arg)
			if i+1 < len(args) && args[i+1] != "--" && acceptsNext(args[i+1]) {
				i++
				options = append(options, args[i])
			} else {
				// Go's flag package requires a value token for a non-boolean
				// flag, so supply the empty optional operand.
				options = append(options, "")
			}
			continue
		}

		if i+1 >= len(args) || valueBoundary(fs, rules, args[i+1]) {
			return Remainder{}, fmt.Errorf("flag %s needs a value", optionSpelling(hyphens, name))
		}
		options = append(options, arg, args[i+1])
		i++
	}

	if err := fs.Parse(options); err != nil {
		return Remainder{}, err
	}
	if fs.NArg() != 0 {
		return Remainder{}, fmt.Errorf("flag parsing left %d unexpected arguments", fs.NArg())
	}
	return remainder, nil
}

// valueBoundary reports whether token after a required option cannot be its
// value. A registered option in any spelling is a boundary. In long-only mode
// only a double-dash token is a boundary; --name=--value remains the escape
// for a value that begins with --.
func valueBoundary(fs *flag.FlagSet, rules Rules, token string) bool {
	if token == "--" {
		return true
	}
	if rules.LongOnly {
		return strings.HasPrefix(token, "--")
	}
	return registeredOption(fs, token)
}

// registeredOption reports whether token is an option name registered in fs,
// with one or two leading hyphens and an optional inline assignment. Other
// dash-leading tokens, such as -demo, remain valid operands.
func registeredOption(fs *flag.FlagSet, token string) bool {
	if token == "" || token == "-" || token == "--" {
		return false
	}
	hyphens := leadingHyphens(token)
	if hyphens == 0 || hyphens > 2 {
		return false
	}
	name, _, _ := strings.Cut(token[hyphens:], "=")
	return name != "" && fs.Lookup(name) != nil
}

func leadingHyphens(arg string) int {
	count := 0
	for count < len(arg) && arg[count] == '-' {
		count++
	}
	return count
}

func optionSpelling(hyphens int, name string) string {
	if hyphens == 2 {
		return "--" + name
	}
	return "-" + name
}
