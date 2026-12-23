// Merges normalized subgraphs into one graph.
package merge

import (
	"github.com/wundergraph/cosmo/composition-go/authorization"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// A field that an interface object adds to an object.
type addedField struct {
	namedType syntax.Sym
	object    syntax.Sym
	field     syntax.Sym
}

type Merger struct {
	Names      *syntax.Interner
	Ast        *syntax.Ast
	Subgraphs  []subgraph.Subgraph
	Interfaces *EntityInterfaces
	Out        *Supergraph
	// The types of the merged graph.
	Types subgraph.TypeIndex
	// The types of the subgraph at hand.
	localTypes subgraph.TypeIndex
	// Interface objects are adding their fields to the objects behind the interface.
	isExtending bool
	// Fields added that way: named type, object and field.
	addedFields []addedField
	definitions Definitions
	// By place.
	mergedRequirements []authorization.Requirement
	// From fields of interface objects to the fields that they add.
	copies []authorization.Link
}

// `records_references` is needed for contracts, which can make any type inaccessible.
func Merge(
	names *syntax.Interner,
	ast *syntax.Ast,
	subgraphs []subgraph.Subgraph,
	batch Batch,
	interfaces *EntityInterfaces,
	recordsReferences bool,
) (*Supergraph, subgraph.TypeIndex) {
	composed, executable := batch.Composed, batch.Executable
	facts := batch.Facts
	definitions := facts.Authorization
	facts.Authorization = Definitions{}
	mergedRequirements := facts.MergedRequirements
	facts.MergedRequirements = nil
	out := NewSupergraph(facts, recordsReferences)
	merger := Merger{
		Names:              names,
		Ast:                ast,
		Subgraphs:          subgraphs,
		Interfaces:         interfaces,
		Out:                out,
		Types:              subgraph.TypeIndex{},
		localTypes:         subgraph.TypeIndex{},
		isExtending:        false,
		addedFields:        nil,
		definitions:        definitions,
		mergedRequirements: mergedRequirements,
		copies:             nil,
	}
	merger.MergeDirectiveDefinitions(&composed, &executable)
	merger.run()
	return merger.Out, merger.Types
}

func (m *Merger) run() {
	for position := range len(m.Subgraphs) {
		m.renameRootTypes(position)
		m.AddImplicitKeys(position)
		m.MergeTypes(position)
	}
	m.ResolveDisparities()
	m.ExtendInterfaceObjects()
	m.CompleteAuthorization()
}

// Root types get the names of the merged graph wherever a field returns them.
func (m *Merger) renameRootTypes(position int) {
	subgraph := &m.Subgraphs[position]
	for index, name := range subgraph.Operations.Keys() {
		defaultName := subgraph.Operations.ValueAt(index).DefaultType()
		if defaultName == name {
			continue
		}
		for field := range subgraph.Fields {
			if subgraph.Fields[field].Node.OfType.Name == name {
				subgraph.Fields[field].Node.OfType.Name = defaultName
			}
		}
	}
}

func (m *Merger) text(name syntax.Sym) string {
	return m.Names.Text(name)
}
