package astprinter

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
)

func stringContents(doc *ast.Document) []string {
	contents := make([]string, 0, len(doc.StringValues))
	for ref := range doc.StringValues {
		if doc.StringValueIsBlockString(ref) {
			contents = append(contents, doc.BlockStringValueContentString(ref))
			continue
		}
		contents = append(contents, doc.StringValueContentString(ref))
	}
	return contents
}

func TestBlockStringContents(t *testing.T) {
	doc, report := astparser.ParseGraphqlDocumentString(`{ f(a: """x""") f(a: """
	  x
	""") f(a: """  x""") f(a: """   """) }`)
	require.False(t, report.HasErrors())
	require.Equal(t, "x", doc.StringValueContentString(1))
	require.True(t, doc.StringValuesAreEquals(0, 1))
	require.False(t, doc.StringValuesAreEquals(0, 2))
	require.Nil(t, doc.BlockStringValueContentBytes(3))
}

func TestBlockDescriptionRoundTrip(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{`  \x`, `  \x`},
		{"  \\x\ny", "  \\x\ny"},
		{"\rfirst\r  code", "first\n  code"},
	} {
		src := `type Query { """` + tc.source + `""" f: String }`
		for range 2 {
			doc, report := astparser.ParseGraphqlDocumentString(src)
			require.False(t, report.HasErrors())
			require.Equal(t, tc.want, strings.ReplaceAll(doc.FieldDefinitionDescriptionString(0), "\r", "\n"))
			var err error
			src, err = PrintString(&doc)
			require.NoError(t, err)
		}
	}
}

// A printed document must parse back with the same strings and print as the
// same text. The seeds run as regular tests.
func FuzzPrintedDocumentParsesAsTheSameDocument(f *testing.F) {
	seeds := []string{
		`{ a(b: "c \" d \\") }`,
		`{ field(arg: """  \x""") }`,
		"{ a(b: \"\"\"\n    indented\n  less indented\n\"\"\") }",
		"{ a(b: \"\"\"\n  two\n  lines\n\"\"\") }",
		`{ a(b: """c "d" \ e \""" f""") }`,
		`{ a(b: """c\ """) }`,
		`{ a(b: """c" """) }`,
		`{ a(b: """ " """) }`,
		`{ a(b: """\""" c""") }`,
		`{ a(b: """c " """) }`,
		`{ a(b: """c\"""" """) }`,
		"{ a(b: \"c\x00d\") }",
		`"""a""" query { b }`,
		"\"\"\"a\n  \r b\"\"\" type C",
		"\"a\\\n  b\" type C",
		"\"\"\"\n  one\n    two\\ \n\"\"\" query A(\"b \\\" c\" $d: Int) { e }",
		"type A { \"\"\"  b\"\"\" c(\"\"\"\n d \\\"\"\" e \n\n\"\"\" f: Int): Int }",
		`query @live { employees { id } }`,
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		first, report := astparser.ParseGraphqlDocumentString(input)
		if report.HasErrors() {
			return
		}
		printed, err := PrintString(&first)
		if err != nil {
			return
		}
		second, report := astparser.ParseGraphqlDocumentString(printed)
		require.False(t, report.HasErrors(), "%q printed as %q: %s", input, printed, report.Error())
		require.Equal(t, stringContents(&first), stringContents(&second), "%q printed as %q", input, printed)

		printedAgain, err := PrintString(&second)
		require.NoError(t, err)
		require.Equal(t, printed, printedAgain, "%q", input)
	})
}
