// Composes subgraphs into one graph, and into contracts of it.
package compose

import (
	"slices"
	"strings"
	"unsafe"

	"github.com/wundergraph/cosmo/composition-go/merge"
	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/normalize"
	"github.com/wundergraph/cosmo/composition-go/resolvability"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/supergraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

type FederationOptions struct {
	IgnoreExternalKeys             bool
	DisableResolvabilityValidation bool
}

type ContractInput struct {
	Name    syntax.Sym
	Exclude []syntax.Sym
	Include []syntax.Sym
}

type Failure struct {
	Errors   []string
	Warnings []subgraph.Warning
}

type Composition struct {
	Schemas  supergraph.Schemas
	Warnings []subgraph.Warning
}

// The merged state that the graph and all its contracts are built from.
type Federation struct {
	Subgraphs []subgraph.Subgraph
	graph     *merge.Supergraph
	types     subgraph.TypeIndex
	warnings  []subgraph.Warning
}

func copied(warnings []subgraph.Warning) []subgraph.Warning {
	copied := make([]subgraph.Warning, 0, len(warnings))
	for _, warning := range warnings {
		copied = append(copied, subgraph.Warning{Message: warning.Message, Subgraph: warning.Subgraph})
	}
	return copied
}

// `read_sdl` appends the schema of the subgraph at a position, so that only one has to be in memory.
// `has_contracts` keeps track of references to all types, because a contract can hide any of them.
func NewFederation(
	workspace *normalize.Workspace,
	names []syntax.Sym,
	readSdl func(int, *[]byte),
	options FederationOptions,
	hasContracts bool,
) (*Federation, Failure, bool) {
	if len(names) == 0 {
		errors := []string{messages.MinimumSubgraphRequirementError}
		return nil, Failure{Errors: errors, Warnings: nil}, false
	}
	found := merge.CheckNames(workspace.Names, names)
	hasValidNames := len(found) == 0
	allNames := subgraph.SymSetOf(names)
	normalizeOptions := normalize.Options{IgnoreExternalKeys: options.IgnoreExternalKeys}
	batch := merge.Batch{}
	subgraphs := make([]subgraph.Subgraph, 0, len(names))
	var warnings []subgraph.Warning
	firstDefinition, firstField := len(workspace.Ast.Definitions), len(workspace.Ast.Fields)
	var sdl []byte
	for position, name := range names {
		sdl = sdl[:0]
		readSdl(position, &sdl)
		// A syntax error anywhere is reported instead of everything else, so parsing goes on after other errors.
		// Go: the text is read in place, as Rattle borrows it. The interner copies every name and string it keeps,
		// so nothing refers to `sdl` once it is overwritten with the next subgraph.
		definitions, error_, ok := syntax.Parse(unsafe.String(unsafe.SliceData(sdl), len(sdl)), workspace.Names, workspace.Ast)
		if !ok {
			error_ := messages.SubgraphInvalidSyntaxError(strings.Join([]string{"Syntax Error: ", error_}, ""))
			return nil, Failure{Errors: []string{error_}, Warnings: nil}, false
		}
		if !hasValidNames {
			continue
		}
		normalized := normalize.Normalize(workspace, name, definitions, normalizeOptions)
		workspace.Ast.Definitions = workspace.Ast.Definitions[:firstDefinition]
		workspace.Ast.Fields = workspace.Ast.Fields[:firstField]
		warnings = append(warnings, normalized.Warnings...)
		normalized.Warnings = nil
		if len(normalized.Errors) != 0 {
			batch.Reject(workspace.Names, name, normalized.Errors)
			continue
		}
		batch.Add(workspace.Names, normalized.Subgraph, uint32(len(subgraphs)), &allNames)
		warnings = append(warnings, batch.Warnings...)
		batch.Warnings = nil
		subgraphs = append(subgraphs, *normalized.Subgraph)
	}
	if !hasValidNames {
		return nil, Failure{Errors: found, Warnings: warnings}, false
	}
	found = batch.TakeErrors(workspace.Names)
	if len(found) != 0 {
		return nil, Failure{Errors: found, Warnings: warnings}, false
	}
	batch.Finish(subgraphs)
	interfaces, errors, ok := merge.NewEntityInterfaces(workspace.Names, subgraphs)
	if !ok {
		return nil, Failure{Errors: errors, Warnings: warnings}, false
	}
	graph, types :=
		merge.Merge(workspace.Names, workspace.Ast, subgraphs, batch, interfaces, hasContracts)
	return &Federation{Subgraphs: subgraphs, graph: graph, types: types, warnings: warnings}, Failure{}, true
}

func (self *Federation) build(workspace *normalize.Workspace, marks *supergraph.Marks, room []byte) (Composition, Failure, bool) {
	source := supergraph.Source{
		Names:     workspace.Names,
		Ast:       workspace.Ast,
		Builtins:  workspace.Builtins,
		Subgraphs: self.Subgraphs,
		Graph:     self.graph,
		Types:     &self.types,
	}
	built := supergraph.Build(source, marks, room)
	warnings := copied(self.warnings)
	warnings = append(warnings, built.Warnings...)
	built.Warnings = nil
	if len(built.Errors) == 0 {
		return Composition{Schemas: built.Schemas, Warnings: warnings}, Failure{}, true
	} else {
		return Composition{}, Failure{Errors: built.Errors, Warnings: warnings}, false
	}
}

// The graph itself. `room` is an empty string that the router's schema is printed to.
func (self *Federation) Compose(
	workspace *normalize.Workspace,
	options FederationOptions,
	room []byte,
) (Composition, Failure, bool) {
	composition, failure, ok := self.build(workspace, &supergraph.Marks{}, room)
	if !ok {
		return Composition{}, failure, false
	}
	if len(self.Subgraphs) > 1 && !options.DisableResolvabilityValidation {
		errors := resolvability.Check(workspace.Names, self.graph, &self.types, self.Subgraphs)
		if len(errors) != 0 {
			warnings := composition.Warnings
			composition.Warnings = nil
			return Composition{}, Failure{Errors: errors, Warnings: warnings}, false
		}
	}
	return composition, Failure{}, true
}

// A variant of the graph that hides what the tags exclude.
func (self *Federation) ComposeContract(workspace *normalize.Workspace, contract *ContractInput) (Composition, Failure, bool) {
	var conflicting []string
	for _, tag := range contract.Exclude {
		if slices.Contains(contract.Include, tag) {
			conflicting = append(conflicting, workspace.Names.Text(tag))
		}
	}
	if len(conflicting) != 0 {
		errors := []string{messages.IntersectingExcludeAndIncludeContractTagsError(conflicting)}
		return Composition{}, Failure{Errors: errors, Warnings: copied(self.warnings)}, false
	}
	return self.build(workspace, supergraph.Mark(self.graph, contract.Include, contract.Exclude), nil)
}
