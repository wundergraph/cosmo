// Directive definitions, and the steps of normalization in order.
package normalize

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/scopes"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

func (n *Normalizer) Run(definitions syntax.Span) {
	n.CollectDeclarations(definitions)
	n.CollectTypes(definitions)
	for _, directive := range slices.Clone(n.UsedDirectives) {
		if directive == syntax.Context || directive == syntax.FromContext || directive == syntax.Policy {
			warning := messages.UnsupportedDirectiveWarning(n.Text(directive))
			n.Warn(warning)
		}
	}
	n.ValidateDirectives(n.Schema.Directives, Place{Kind: PlaceSchema})
	if n.DefinedDirectives.Contains(syntax.Defer) || slices.Contains(n.UsedDirectives, syntax.Defer) {
		n.Warn(messages.UserDefinedDeferWarning())
	}
	if !n.ReadLinks() {
		return
	}
	for position := range len(n.Out.Types) {
		n.ValidateTypeDirectives(position)
	}
	for position := range len(n.Out.CustomDirectives) {
		custom := n.Out.CustomDirectives[position]
		if custom.Name != syntax.OneOf {
			n.ValidateArguments(custom.Arguments, syntax.KindDirective, custom.Name, syntax.Empty)
			n.sanitizeWrittenDefaults(n.Ast.Definitions[custom.Definition].Members)
		}
	}
	if len(n.ExcessiveScopes) != 0 {
		coordinates := slices.Clone(n.ExcessiveScopes)
		limit := int64(scopes.MaxAlternatives)
		n.Errors = append(n.Errors, messages.OrScopesLimitError(limit, coordinates))
	}
	n.reportMissingDescriptions()
	n.ProvideKeyFields()
	n.FinishTypes()
	n.Out.IsEventDriven = n.EventDirectives != 0
	n.ConfigureConditionalFieldSets()
	n.ConfigureKeys()
	n.CheckRootTypes()
	n.CheckReferences()
	for position, custom := range n.Out.CustomDirectives {
		if !custom.IsComposed && custom.LocationBits&subgraph.ExecutableLocations != 0 {
			n.Out.FederatedDirectives.Insert(custom.Name, uint32(position))
		}
	}
	if n.Out.IsEventDriven {
		n.ValidateEventDrivenSubgraph()
	}
	n.CheckExternalFields()
	if len(n.Errors) == 0 {
		n.PrintSchema()
	}
	n.Out.Types = slices.DeleteFunc(n.Out.Types, func(definition subgraph.TypeDef) bool {
		isKept := definition.Extension != subgraph.ExtensionRemoved
		if !isKept {
			n.Types.Unset(definition.Name)
		}
		return !isKept
	})
}

// The definition of a directive prints from what was written.
func (n *Normalizer) sanitizeWrittenDefaults(written syntax.Span) {
	for position := int(written.Start); position < int(written.End); position++ {
		if named, ok := n.TypeNamed(n.Ast.Members[position].OfType.Name); ok {
			n.SanitizeDefault(position, named.Kind)
		}
	}
}

func (n *Normalizer) reportMissingDescriptions() {
	for _, undescribed := range n.Undescribed {
		isDescribed := false
		if undescribed.HasTypePosition {
			isDescribed = n.Out.Types[undescribed.TypePosition].Description.Kind != syntax.DescriptionAbsent
		}
		if !isDescribed {
			name := n.Names.Text(undescribed.Name)
			n.Errors = append(n.Errors, messages.ConfigureDescriptionNoDescriptionError(undescribed.Kind, name))
		}
	}
}

func (n *Normalizer) CollectDirectiveDefinition(position uint32) {
	definition := n.Ast.Definitions[position]
	name := definition.Name
	if !n.DefinedDirectives.Insert(name) {
		error_ := messages.DuplicateDirectiveDefinitionError(n.Text(name))
		n.Errors = append(n.Errors, error_)
		return
	}
	if name == syntax.Defer {
		return
	}
	n.CollectDirectiveCosts(&definition)
	if subgraph.IsVersionTwoDirective(name) {
		n.Out.IsVersionTwo = true
		n.Out.DirectiveNames.Insert(name)
	}
	if _, ok := n.Builtins.Directive(name); ok {
		return
	}
	n.Out.DirectiveNames.Insert(name)
	arguments, duplicates := n.collectDirectiveArguments(name, definition.Members)
	locations := n.collectLocations(definition.Names)
	if len(duplicates) != 0 {
		duplicates := subgraph.Texts(n.Names, duplicates)
		message := messages.DuplicateDirectiveDefinitionArgumentErrorMessage(duplicates)
		error_ := messages.InvalidDirectiveDefinitionError(n.Text(name), []string{message})
		n.Errors = append(n.Errors, error_)
	}
	n.Out.CustomDirectives = append(n.Out.CustomDirectives, subgraph.CustomDirective{
		Name:         name,
		Description:  definition.Description,
		Arguments:    arguments,
		Locations:    locations,
		LocationBits: subgraph.LocationBits(n.Ast.NamesOf(locations)),
		IsRepeatable: definition.IsRepeatable,
		IsComposed:   false,
		IsReferenced: false,
		MajorVersion: -1,
		MinorVersion: -1,
		Definition:   position,
	})
}

// The definition prints as it was written, so its arguments are copied.
func (n *Normalizer) collectDirectiveArguments(directive syntax.Sym, written syntax.Span) (syntax.Span, []syntax.Sym) {
	parent := "@" + n.Text(directive)
	var collected []syntax.Member
	var duplicates []syntax.Sym
	for position := int(written.Start); position < int(written.End); position++ {
		node := n.Ast.Members[position]
		if slices.ContainsFunc(collected, func(other syntax.Member) bool { return other.Name == node.Name }) {
			if !slices.Contains(duplicates, node.Name) {
				duplicates = append(duplicates, node.Name)
			}
			continue
		}
		n.CheckDefault(&node, "argument", parent)
		node = n.NormalizeInputValue(node, directive, "@")
		n.CheckDescription(&node, "Argument")
		collected = append(collected, node)
	}
	start := uint32(len(n.Ast.Members))
	n.Ast.Members = append(n.Ast.Members, collected...)
	return syntax.Span{Start: start, End: uint32(len(n.Ast.Members))}, duplicates
}

func (n *Normalizer) collectLocations(written syntax.Span) syntax.Span {
	var collected []syntax.Sym
	var reported []syntax.Sym
	for position := int(written.Start); position < int(written.End); position++ {
		location := n.Ast.Names[position]
		if slices.Contains(reported, location) {
			continue
		}
		var error_ string
		if subgraph.LocationBit(location)&(subgraph.ExecutableLocations|subgraph.TypeSystemLocations) == 0 {
			error_ = messages.InvalidDirectiveDefinitionLocationError(n.Text(location))
		} else if slices.Contains(collected, location) {
			error_ = messages.DuplicateDirectiveDefinitionLocationError(n.Text(location))
		} else {
			collected = append(collected, location)
			continue
		}
		n.Errors = append(n.Errors, error_)
		reported = append(reported, location)
	}
	if len(collected) == written.Len() {
		return written
	}
	start := uint32(len(n.Ast.Names))
	n.Ast.Names = append(n.Ast.Names, collected...)
	return syntax.Span{Start: start, End: uint32(len(n.Ast.Names))}
}
