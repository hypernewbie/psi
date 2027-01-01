package skills

import (
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
)

// Keep spans local to annotation parses. A Goldmark context key would add
// storage to every parse, including the terminal renderer's parses.
type annotationFenceContext struct {
	parser.Context
	spans []annotationFenceSpan
}

var annotationFenceParser = func() parser.Parser {
	// Goldmark documents this priority for its default fenced-code parser.
	const fencedCodePriority = 700
	blocks := parser.DefaultBlockParsers()
	for i := range blocks {
		if blocks[i].Priority == fencedCodePriority {
			blocks[i].Value = annotationFenceRecorder{parser.NewFencedCodeBlockParser()}
			break
		}
	}
	return parser.NewParser(parser.WithBlockParsers(blocks...))
}()

// Goldmark exposes the code body in the AST, but the opener's info string
// and the closing marker must also be excluded from annotation recognition.
// Record the consumed source span as the existing block parser runs.
type annotationFenceRecorder struct{ parser.BlockParser }

type annotationFenceSpan struct{ start, end int }

func (p annotationFenceRecorder) Open(parent ast.Node, reader gmtext.Reader, ctx parser.Context) (ast.Node, parser.State) {
	_, line := reader.PeekLine()
	node, state := p.BlockParser.Open(parent, reader, ctx)
	if node != nil {
		fences := ctx.(*annotationFenceContext)
		fences.spans = append(fences.spans, annotationFenceSpan{start: line.Start, end: line.Stop})
	}
	return node, state
}

func (p annotationFenceRecorder) Continue(node ast.Node, reader gmtext.Reader, ctx parser.Context) parser.State {
	_, line := reader.PeekLine()
	_, before := reader.Position()
	state := p.BlockParser.Continue(node, reader, ctx)
	_, after := reader.Position()
	// A closing marker is consumed even though Continue returns Close.
	if state&parser.Continue != 0 || before != after {
		spans := ctx.(*annotationFenceContext).spans
		spans[len(spans)-1].end = line.Stop
	}
	return state
}

func annotationFences(text string) []annotationFenceSpan {
	if !strings.Contains(text, "```") && !strings.Contains(text, "~~~") {
		return nil
	}
	ctx := &annotationFenceContext{Context: parser.NewContext()}
	annotationFenceParser.Parse(gmtext.NewReader([]byte(text)), parser.WithContext(ctx))
	return ctx.spans
}
