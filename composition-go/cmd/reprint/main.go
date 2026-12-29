// Reads files of GraphQL separated by a zero byte and prints each one again, or its syntax error.
package main

import (
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// Whether a field or input value parsed since `fields` and `members` has a type with too many lists.
func hasTooDeep(ast *syntax.Ast, fields, members int) bool {
	for _, member := range ast.Fields[fields:] {
		if member.OfType.TooDeep {
			return true
		}
	}
	for _, member := range ast.Members[members:] {
		if member.OfType.TooDeep {
			return true
		}
	}
	return false
}

func main() {
	bytes, err := io.ReadAll(os.Stdin)
	if err != nil {
		panic(err)
	}
	// `read_to_string` refuses text that isn't UTF-8.
	if !utf8.Valid(bytes) {
		panic("stream did not contain valid UTF-8")
	}
	input := string(bytes)
	interner := syntax.NewInterner()
	ast := syntax.NewAst()
	var output strings.Builder
	for _, source := range strings.Split(input, "\x00") {
		fields, members := len(ast.Fields), len(ast.Members)
		span, message, ok := syntax.Parse(source, interner, ast)
		if ok && hasTooDeep(ast, fields, members) {
			// The syntax tree keeps 30 lists at most, so printing would leave some out.
			output.WriteString("Unsupported: a type has more than 30 lists.")
		} else if ok {
			printer := syntax.NewPrinter(ast, interner)
			printer.Definitions(ast.Definitions[span.Start:span.End])
			output.Write(printer.Output)
		} else {
			output.WriteString("Syntax Error: " + message)
		}
		output.WriteByte(0)
	}
	if _, err := os.Stdout.WriteString(output.String()); err != nil {
		panic(err)
	}
}
