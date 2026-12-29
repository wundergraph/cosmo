// Descriptions and directives, which every declaration can have.

package supergraph

import (
	"slices"
	"strconv"

	"github.com/wundergraph/cosmo/composition-go/merge"
	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/scopes"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// A declaration as far as its directives are concerned.
type Node struct {
	// A position in `Supergraph::extras`, or `NONE`.
	Extras   uint32
	Location syntax.Sym
	// A contract hides it.
	IsMarked               bool
	RequiresAuthentication bool
	Scopes                 []scopes.AllOf
	// The levels of `@semanticNonNull` on a field.
	NullLevels    uint32
	HasNullLevels bool
}

func NewNode(extras uint32, location syntax.Sym, isMarked bool) Node {
	return Node{Extras: extras, Location: location, IsMarked: isMarked, RequiresAuthentication: false, Scopes: nil, NullLevels: 0, HasNullLevels: false}
}

func printLevels(printer *syntax.Printer, levels uint32) {
	printer.Output = append(printer.Output, " @semanticNonNull(levels: ["...)
	isFirst := true
	for level := range uint32(32) {
		if levels>>level&1 == 1 {
			if !isFirst {
				printer.Output = append(printer.Output, ", "...)
			}
			isFirst = false
			printer.Output = strconv.AppendUint(printer.Output, uint64(level), 10)
		}
	}
	printer.Output = append(printer.Output, "])"...)
}

// The description, and an error if several subgraphs claim to provide it.
func (b *builder) Description(
	extras uint32,
	merged syntax.Description,
	coordinates func() string,
) (syntax.Description, string, bool) {
	found, ok := b.graph.ExtrasOf(extras)
	if !ok {
		return merged, "", false
	}
	var subgraphs []string
	text := syntax.Empty
	for _, configured := range found.Descriptions {
		if configured.Description.Propagate {
			subgraphs = append(subgraphs, b.subgraphName(configured.Subgraph))
			text = configured.Description.Text
		}
	}
	switch {
	case len(subgraphs) == 0:
		return merged, "", false
	case len(subgraphs) == 1 && text == syntax.Empty:
		return syntax.Description{Kind: syntax.DescriptionAbsent}, "", false
	case len(subgraphs) == 1:
		return syntax.Description{Kind: syntax.DescriptionBlock, Sym: text}, "", false
	default:
		return syntax.Description{Kind: syntax.DescriptionAbsent},
			messages.ConfigureDescriptionPropagationError(coordinates(), subgraphs), true
	}
}

func (b *builder) ReportAll(error string, hasError bool) {
	if hasError {
		b.report(error)
	}
}

// Returns false if any of the directives is invalid. Warnings are only of interest for some nodes.
func (b *builder) PrintDirectives(
	audience audience,
	node Node,
	warns bool,
	coordinates func() string,
) bool {
	graph := b.graph
	isValid := true
	if extras, ok := graph.ExtrasOf(node.Extras); ok {
		if audience == audienceRouter {
			for _, tag := range extras.Tags {
				b.router.Output = append(b.router.Output, ' ')
				b.router.Directive(tag.Directive)
			}
		}
		if extras.IsDeprecated {
			var reason string
			if extras.Deprecation == syntax.Empty {
				reason = "No longer supported"
			} else {
				reason = b.text(extras.Deprecation)
			}
			output := &b.printer(audience).Output
			*output = append(*output, " @deprecated(reason: "...)
			syntax.PrintString(output, reason)
			*output = append(*output, ')')
		}
		for _, directive := range extras.Directives {
			name, uses := directive.Name, directive.Uses
			if name == syntax.SemanticNonNull && node.Location == syntax.FieldDefinitionUpper {
				levels := uint32(1)
				if node.HasNullLevels {
					levels = node.NullLevels
				}
				printLevels(b.printer(audience), levels)
			} else if audience == audienceClient {
				if name == syntax.OneOf || name == syntax.SemanticNonNull {
					b.client.Output = append(b.client.Output, ' ')
					b.client.Directive(uses[0])
				}
			} else {
				// `&=` evaluates both sides, so the uses are always printed.
				if !b.printUses(name, uses, node.Location, warns, coordinates) {
					isValid = false
				}
			}
		}
	}
	if audience == audienceClient {
		return isValid
	}
	if node.IsMarked {
		b.router.Output = append(b.router.Output, " @inaccessible"...)
	}
	if node.RequiresAuthentication {
		b.router.Output = append(b.router.Output, " @authenticated"...)
	}
	if len(node.Scopes) != 0 {
		b.printScopes(node.Scopes)
	}
	return isValid
}

func (b *builder) printScopes(alternatives []scopes.AllOf) {
	b.router.Output = append(b.router.Output, " @requiresScopes(scopes: ["...)
	for index, allOf := range alternatives {
		if index == 0 {
			b.router.Output = append(b.router.Output, "["...)
		} else {
			b.router.Output = append(b.router.Output, ", ["...)
		}
		for index, scope := range allOf {
			if index > 0 {
				b.router.Output = append(b.router.Output, ", "...)
			}
			scope := b.text(syntax.Sym(scope))
			syntax.PrintString(&b.router.Output, scope)
		}
		b.router.Output = append(b.router.Output, ']')
	}
	b.router.Output = append(b.router.Output, "])"...)
}

func (b *builder) printUses(
	name syntax.Sym,
	uses []syntax.Directive,
	location syntax.Sym,
	warns bool,
	coordinates func() string,
) bool {
	graph := b.graph
	definition, ok := graph.Directives.Get(name)
	if !ok {
		// A built-in directive, which its subgraph has validated.
		b.router.Output = append(b.router.Output, ' ')
		b.router.Directive(uses[0])
		return true
	}
	// Operations can use an executable directive, but its uses within a schema concern the subgraph only.
	// Without a use in a subgraph that composes it, a composed directive is dropped.
	if !definition.IsComposed || !definition.IsReferenced {
		return true
	}
	var printed []string
	var distinct []*syntax.Directive
	for index := range uses {
		directive := &uses[index]
		printer := syntax.NewPrinter(b.source.Ast, b.names)
		printer.Directive(*directive)
		if !slices.Contains(printed, string(printer.Output)) {
			printed = append(printed, string(printer.Output))
			distinct = append(distinct, directive)
		}
	}
	if !b.validateUses(definition, distinct, location, coordinates) {
		return false
	}
	if len(distinct) > 1 && !definition.IsRepeatable {
		if warns {
			text := b.text(name)
			b.warn(messages.InvalidRepeatedComposedDirectiveWarning(coordinates(), text, printed[0]))
		}
		distinct = distinct[:1]
	}
	for _, directive := range distinct {
		b.router.Output = append(b.router.Output, ' ')
		b.router.Directive(*directive)
	}
	return true
}

// The types of the merged graph can differ from those of the subgraph that uses the directive.
func (b *builder) validateUses(
	definition *merge.MergedDirective,
	uses []*syntax.Directive,
	location syntax.Sym,
	coordinates func() string,
) bool {
	name := b.text(definition.Name)
	var found []string
	if !slices.Contains(definition.Locations, location) {
		found = append(found, messages.InvalidDirectiveLocationError(coordinates(), name, b.text(location)))
	}
	for index, directive := range uses {
		invalid := b.validateUse(definition, directive)
		if len(invalid) != 0 {
			found = append(found, messages.InvalidCustomDirectiveError(coordinates(), name, invalid, subgraph.Ordinal(index+1)))
		}
	}
	isValid := len(found) == 0
	for _, error := range found {
		b.report(error)
	}
	return isValid
}

func (b *builder) validateUse(definition *merge.MergedDirective, directive *syntax.Directive) []string {
	inputs := b.graph.Inputs
	var required []syntax.Sym
	for _, argument := range definition.Arguments {
		argument := &inputs[argument]
		if argument.OfType.IsRequired() && argument.Default.Kind == syntax.ValueAbsent {
			required = append(required, argument.Name)
		}
	}
	var found []string
	if directive.Arguments.IsEmpty() {
		if len(required) != 0 {
			found = append(found, messages.UndefinedRequiredArgumentsError(subgraph.Texts(b.names, required)))
		}
		return found
	}
	defined, duplicates, unexpected := subgraph.NewSymSet(), subgraph.NewSymSet(), subgraph.NewSymSet()
	for _, argument := range b.source.Ast.ArgumentsOf(directive.Arguments) {
		if !defined.Insert(argument.Name) {
			duplicates.Insert(argument.Name)
			continue
		}
		var declared *merge.MergedInput
		for _, position := range definition.Arguments {
			if inputs[position].Name == argument.Name {
				declared = &inputs[position]
				break
			}
		}
		if declared == nil {
			unexpected.Insert(argument.Name)
			continue
		}
		if !b.isValidValue(declared.OfType, 0, argument.Value) {
			found = append(found, messages.InvalidArgumentValueError(
				b.text(argument.Name),
				subgraph.TypeText(b.names, declared.OfType),
				merge.PrintValue(b.source.Ast, b.names, argument.Value),
			))
		}
	}
	if !duplicates.IsEmpty() {
		found = append(found, messages.DuplicateArgumentDefinitionError(subgraph.Texts(b.names, duplicates.AsSlice())))
	}
	if !unexpected.IsEmpty() {
		found = append(found, messages.UnexpectedArgumentProvisionError(subgraph.Texts(b.names, unexpected.AsSlice())))
	}
	required = slices.DeleteFunc(required, func(name syntax.Sym) bool { return defined.Contains(name) })
	if len(required) != 0 {
		found = append(found, messages.UndefinedRequiredArgumentsError(subgraph.Texts(b.names, required)))
	}
	return found
}

// Whether a value can belong to a type. `level` is the list level it stands at.
func (b *builder) isValidValue(ofType syntax.Type, level uint8, value syntax.Value) bool {
	if value.Kind == syntax.ValueNull {
		return ofType.Required>>level&1 == 0
	}
	if level < ofType.Lists {
		switch value.Kind {
		case syntax.ValueList:
			items := b.source.Ast.ItemsOf(value.Span)
			for _, item := range items {
				if !b.isValidValue(ofType, level+1, item) {
					return false
				}
			}
			return true
		// A single value stands for a list of one.
		default:
			return b.isValidValue(ofType, ofType.Lists, value)
		}
	}
	switch ofType.Name {
	case syntax.BooleanScalar:
		return value.Kind == syntax.ValueBoolean
	case syntax.FloatScalar:
		return value.Kind == syntax.ValueFloat || value.Kind == syntax.ValueInt
	case syntax.IDScalar:
		_, isString := subgraph.StringOf(value)
		return value.Kind == syntax.ValueInt || isString
	case syntax.IntScalar:
		return value.Kind == syntax.ValueInt
	case syntax.ContextFieldValue,
		syntax.FederationPolicy,
		syntax.FieldSetScalar,
		syntax.ScopeScalar,
		syntax.StringScalar:
		_, isString := subgraph.StringOf(value)
		return isString
	case syntax.LinkImport:
		return true
	case syntax.LinkPurpose:
		return value.Kind == syntax.ValueEnum && (value.Sym == syntax.Security || value.Sym == syntax.Execution)
	case syntax.CosmoStreamsDeliveryGuarantees,
		syntax.EdfsNatsStreamConfiguration,
		syntax.SubscriptionFieldCondition,
		syntax.SubscriptionFilterCondition:
		return value.Kind == syntax.ValueObject
	default:
		name := ofType.Name
		position, ok := b.source.Types.Get(name)
		if !ok {
			return false
		}
		switch b.graph.Types[position].Kind {
		case syntax.KindScalar:
			return true
		case syntax.KindInput:
			return value.Kind == syntax.ValueObject
		case syntax.KindEnum:
			if value.Kind != syntax.ValueEnum && value.Kind != syntax.ValueString && value.Kind != syntax.ValueBlock {
				return false
			}
			text := value.Sym
			child, ok := b.graph.FindChild(position, text)
			return ok && !b.graph.Values[child].IsInaccessible
		default:
			return false
		}
	}
}

func (b *builder) PrintCustomDirectives() {
	graph := b.graph
	for index := range graph.Directives.Values() {
		definition := &graph.Directives.Values()[index]
		start := len(b.router.Output)
		b.separate(audienceRouter)
		b.router.Description(definition.Description)
		b.router.Output = append(b.router.Output, "directive @"...)
		name := b.text(definition.Name)
		b.router.Output = append(b.router.Output, name...)
		arguments, ok := b.DirectiveArguments(definition)
		if !ok {
			b.router.Output = b.router.Output[:start]
			continue
		}
		b.PrintArguments(audienceRouter, arguments)
		if definition.IsRepeatable {
			b.router.Output = append(b.router.Output, " repeatable"...)
		}
		b.router.Output = append(b.router.Output, " on "...)
		b.router.JoinedNames(definition.Locations, " | ")
		if !definition.IsComposed {
			separator := 2
			if start == 0 {
				separator = 0
			}
			text := string(b.router.Output[start+separator:])
			b.separate(audienceClient)
			b.client.Output = append(b.client.Output, text...)
		}
	}
}
