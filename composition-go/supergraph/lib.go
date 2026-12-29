// Checks a merged graph and prints it: the router schema with everything, and the client schema with what
// clients may see.
package supergraph

import (
	"slices"
	"unsafe"

	"github.com/wundergraph/cosmo/composition-go/merge"
	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/scopes"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

type FieldAuthorization struct {
	RequiresAuthentication bool
	All                    []scopes.AllOf
	Any                    []scopes.AllOf
}

// What the router needs to know about a field of the merged graph.
type FieldConfiguration struct {
	TypeName  syntax.Sym
	Field     syntax.Sym
	Arguments []syntax.Sym
	// Behind pointers because few fields have these.
	Filter        *FilterCondition
	Authorization *FieldAuthorization
}

type Schemas struct {
	Router string
	Client string
	// The built-in directives that the router schema defines.
	Directives                []syntax.Sym
	Fields                    []FieldConfiguration
	ShouldIncludeClientSchema bool
}

// Everything that went into a merged graph.
type Source struct {
	Names     *syntax.Interner
	Ast       *syntax.Ast
	Builtins  *subgraph.Builtins
	Subgraphs []subgraph.Subgraph
	Graph     *merge.Supergraph
	Types     *subgraph.TypeIndex
}

type audience uint8

const (
	audienceRouter audience = iota
	audienceClient
)

type builder struct {
	source         Source
	names          *syntax.Interner
	graph          *merge.Supergraph
	marks          *Marks
	router         *syntax.Printer
	client         *syntax.Printer
	configurations []FieldConfiguration
	// Positions in `configurations`, by type and field.
	configurationPositions subgraph.PairMap
	// Set while text is printed for a second time.
	isSilent bool
	errors   []string
	warnings []subgraph.Warning
}

type Built struct {
	Schemas Schemas
	Errors  []string
	// About the whole graph.
	Warnings []subgraph.Warning
}

// `marks` has what a contract hides. The source graph of contracts has none.
// `room` is an empty string that the router's schema is printed to.
func Build(source Source, marks *Marks, room []byte) Built {
	builder := builder{
		source:                 source,
		names:                  source.Names,
		graph:                  source.Graph,
		marks:                  marks,
		router:                 syntax.NewPrinter(source.Ast, source.Names),
		client:                 syntax.PrinterRoomy(source.Ast, source.Names),
		configurations:         nil,
		configurationPositions: subgraph.NewPairMap(),
		isSilent:               false,
		errors:                 slices.Clone(source.Graph.Errors),
		warnings:               nil,
	}
	builder.router.Output = room
	builder.run()
	return Built{
		Schemas: Schemas{
			// The client's text has a buffer of its own that nothing changes again, so it is not copied.
			// The router's is printed to `room`, which the caller reuses.
			Router:     string(builder.router.Output),
			Client:     unsafe.String(unsafe.SliceData(builder.client.Output), len(builder.client.Output)),
			Directives: slices.Clone(source.Graph.UsedDirectives),
			Fields:     builder.configurations,
			ShouldIncludeClientSchema: source.Graph.HasTags ||
				marks.IsContractEffective ||
				!source.Graph.Inaccessible.IsEmpty(),
		},
		Errors:   builder.errors,
		Warnings: builder.warnings,
	}
}

func (b *builder) run() {
	b.printBuiltInDirectives()
	b.ReadFilters()
	if !b.marks.IsContract && len(b.graph.ExcessiveScopes) != 0 {
		coordinates := make([]string, 0, len(b.graph.ExcessiveScopes))
		for _, scopes := range b.graph.ExcessiveScopes {
			coordinates = append(coordinates, scopes)
		}
		b.errors = append(b.errors, messages.OrScopesLimitError(int64(scopes.MaxAlternatives), coordinates))
	}
	b.PrintCustomDirectives()
	b.PrintTypes()
	b.checkQuery()
	if !b.marks.IsContract {
		b.reportInaccessibleRequired()
	}
	if len(b.errors) == 0 {
		b.configureAuthorization()
	}
}

func (b *builder) text(name syntax.Sym) string {
	return b.names.Text(name)
}

func (b *builder) printer(audience audience) *syntax.Printer {
	switch audience {
	case audienceRouter:
		return b.router
	default:
		return b.client
	}
}

func (b *builder) report(error string) {
	if !b.isSilent {
		b.errors = append(b.errors, error)
	}
}

func (b *builder) warn(message string) {
	if !b.isSilent {
		b.warnings = append(b.warnings, subgraph.Warning{Message: message, Subgraph: syntax.Empty})
	}
}

func (b *builder) subgraphName(subgraph uint32) string {
	return b.names.Text(b.source.Subgraphs[subgraph].Name)
}

// Starts a definition.
func (b *builder) separate(audience audience) {
	output := &b.printer(audience).Output
	if len(*output) != 0 {
		*output = append(*output, "\n\n"...)
	}
}

func (b *builder) printBuiltInDirectives() {
	ast, builtins, graph := b.source.Ast, b.source.Builtins, b.source.Graph
	var dependencies []uint32
	for _, name := range graph.UsedDirectives {
		position, ok := builtins.Directive(name)
		if !ok {
			continue
		}
		b.separate(audienceRouter)
		b.router.Definition(ast.Definitions[position])
		if name == syntax.Deprecated || name == syntax.OneOf || name == syntax.SemanticNonNull {
			b.separate(audienceClient)
			b.client.Definition(ast.Definitions[position])
		}
		for _, dependency := range builtins.Dependencies(name) {
			if !slices.Contains(dependencies, dependency) {
				dependencies = append(dependencies, dependency)
			}
		}
	}
	for _, position := range dependencies {
		b.separate(audienceRouter)
		b.router.Definition(ast.Definitions[position])
	}
	if b.marks.IsContract && !slices.Contains(graph.UsedDirectives, syntax.Inaccessible) {
		if position, ok := builtins.Directive(syntax.Inaccessible); ok {
			b.separate(audienceRouter)
			b.router.Definition(ast.Definitions[position])
		}
	}
}

// Makes room for `count` more elements, at least doubling the capacity as Rust's `Vec` does. Go's `append` grows
// large slices by a quarter, which allocates and copies the big flat vectors about five times their final size.
func reserve[T any](s []T, count int) []T {
	if cap(s)-len(s) >= count {
		return s
	}
	return slices.Grow(s, max(len(s), count, 4))
}

func (b *builder) configuration(typeName syntax.Sym, field syntax.Sym) *FieldConfiguration {
	var position int
	if found, ok := b.configurationPositions.Get(uint32(typeName), uint32(field)); ok {
		position = int(found)
	} else {
		position = len(b.configurations)
		b.configurationPositions.Insert(uint32(typeName), uint32(field), uint32(position))
		b.configurations = append(reserve(b.configurations, 1), FieldConfiguration{
			TypeName:      typeName,
			Field:         field,
			Arguments:     nil,
			Filter:        nil,
			Authorization: nil,
		})
	}
	return &b.configurations[position]
}

func (b *builder) configureAuthorization() {
	graph := b.graph
	for position, typeName := range graph.Authorization.Types.Keys() {
		fields := &graph.Authorization.Types.ValueAt(position).Fields
		for position, field := range fields.Keys() {
			inherited := &graph.Authorization.Places.Inherited[*fields.ValueAt(position)]
			// `Clone` copies every list, as the Rattle `clone` of `scopes` and `any` does.
			cloned := inherited.Clone()
			b.configuration(typeName, field).Authorization = &FieldAuthorization{
				RequiresAuthentication: inherited.NeedsAuthentication,
				All:                    cloned.Scopes,
				Any:                    cloned.Any,
			}
		}
	}
}

func (b *builder) reportInaccessibleRequired() {
	for _, position := range b.graph.InaccessibleRequired {
		input := &b.graph.Inputs[position]
		var parent string
		if input.IsArgument {
			parent = subgraph.Coordinates(b.names, input.Parent, input.Field)
		} else {
			parent = b.text(input.Parent)
		}
		coordinates := b.graph.InputCoordinates(b.names, position)
		error :=
			messages.InaccessibleRequiredInputValueError(input.IsArgument, b.text(input.Name), coordinates, parent)
		b.errors = append(b.errors, error)
	}
}

func (b *builder) checkQuery() {
	var query *merge.MergedType
	if position, ok := b.source.Types.Get(syntax.DefaultQuery); ok {
		query = &b.graph.Types[position]
	}
	isVisible := query != nil &&
		query.Kind == syntax.KindObject && slices.ContainsFunc(query.Children, func(field uint32) bool { return !b.isFieldHidden(field) })
	if !isVisible {
		b.errors = append(b.errors, messages.NoQueryRootTypeError(true))
	}
}

func (b *builder) isTypeHidden(position int) bool {
	return b.graph.Types[position].IsInaccessible || b.marks.Types.Contains(position)
}

func (b *builder) isTypeNameHidden(name syntax.Sym) bool {
	position, ok := b.source.Types.Get(name)
	return ok && b.isTypeHidden(position)
}

func (b *builder) isFieldHidden(field uint32) bool {
	return b.graph.Fields[field].IsInaccessible || b.marks.Fields.Contains(int(field))
}

func (b *builder) isInputHidden(input uint32) bool {
	return b.graph.Inputs[input].IsInaccessible || b.marks.Inputs.Contains(int(input))
}

// Whether coordinates are inaccessible by themselves or through what surrounds them.
func (b *builder) areCoordinatesHidden(coordinates string) bool {
	found, ok := b.names.Find(coordinates)
	return ok && b.graph.Inaccessible.Contains(found)
}

// Whether a use of a type is out of the sight of clients.
func (b *builder) isReferenceHidden(reference merge.Reference) bool {
	var parent, field syntax.Sym
	switch reference.Kind {
	case merge.ReferenceField:
		if b.isFieldHidden(reference.Position) {
			return true
		}
		merged := &b.graph.Fields[reference.Position]
		parent, field = merged.Parent, merged.Name
	default:
		if b.isInputHidden(reference.Position) {
			return true
		}
		input := &b.graph.Inputs[reference.Position]
		parent = input.Parent
		if input.IsArgument {
			field = input.Field
		} else {
			field = input.Name
		}
	}
	if b.isTypeNameHidden(parent) ||
		b.areCoordinatesHidden(b.graph.ReferenceCoordinates(b.names, reference)) {
		return true
	}
	position, ok := b.source.Types.Get(parent)
	if !ok {
		return false
	}
	kind := b.graph.Types[position].Kind
	if kind != syntax.KindObject && kind != syntax.KindInterface {
		return false
	}
	child, ok := b.graph.FindChild(position, field)
	return ok && b.isFieldHidden(child)
}
