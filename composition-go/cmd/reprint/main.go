// Reads files of GraphQL separated by a zero byte and prints each one again, or its syntax error.
package main

import (
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/wundergraph/cosmo/composition-go/syntax"
)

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
		span, message, ok := syntax.Parse(source, interner, ast)
		if ok {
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
