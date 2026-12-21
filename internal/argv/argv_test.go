package argv

import (
	"flag"
	"io"
	"slices"
	"testing"
)

func TestOptionalOperandDoesNotConsumeSeparator(t *testing.T) {
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var operands []string
	fs.Func("label", "optional label", func(value string) error {
		operands = append(operands, value)
		return nil
	})
	rules := Rules{Optional: map[string]func(string) bool{
		"label": func(string) bool { return true },
	}}
	args := []string{"--label", "draft", "--label", "--", "--label=literal", ""}
	remainder, err := Parse(fs, args, rules)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(operands, []string{"draft", ""}) {
		t.Errorf("label operands = %q, want draft followed by an empty operand", operands)
	}
	if !remainder.HasDash || len(remainder.Positionals) != 0 || !slices.Equal(remainder.Tail, []string{"--label=literal", ""}) {
		t.Errorf("remainder = %+v, want an opaque tail after --", remainder)
	}
}
