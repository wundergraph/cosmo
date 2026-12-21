// Turns the definitions of one subgraph into its normalized form, and reports what is wrong with them.
package normalize

import (
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// What all subgraphs share.
type Workspace struct {
	Names     *syntax.Interner
	Ast       *syntax.Ast
	Builtins  *subgraph.Builtins
	FieldSets FieldSets
	Types     subgraph.TypeIndex
	// The normalized schemas of all subgraphs.
	Schemas []byte
}

func NewWorkspace() *Workspace {
	names := syntax.NewInterner()
	ast := syntax.NewAst()
	builtins := subgraph.NewBuiltins(names, ast)
	return &Workspace{
		Names:     names,
		Ast:       ast,
		Builtins:  builtins,
		FieldSets: FieldSets{},
		Types:     subgraph.TypeIndex{},
		Schemas:   make([]byte, 0, 1<<19),
	}
}

type Options struct {
	// Accept keys made of `@external` fields.
	IgnoreExternalKeys bool
}

type Normalized struct {
	// Only complete if there are no errors.
	Subgraph *subgraph.Subgraph
	Errors   []string
	Warnings []subgraph.Warning
}

// `definitions` is a range of `Ast::definitions`.
func Normalize(workspace *Workspace, name syntax.Sym, definitions syntax.Span, options Options) Normalized {
	normalizer := NewNormalizer(workspace, name, options)
	normalizer.Run(definitions)
	return normalizer.Finish()
}
