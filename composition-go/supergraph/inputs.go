// Arguments and input fields. One that some subgraph does not know can't be part of the graph.

package supergraph

import (
	"bytes"

	"github.com/wundergraph/cosmo/composition-go/merge"
	"github.com/wundergraph/cosmo/composition-go/merging"
	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// Prints an input value. Returns false if it is invalid.
func (b *builder) PrintInput(audience audience, position uint32) bool {
	input := &b.graph.Inputs[position]
	names := b.names
	graph := b.graph
	coordinates := func() string { return graph.InputCoordinates(names, position) }
	description, error, hasError := b.Description(input.Extras, input.Description, coordinates)
	var location syntax.Sym
	if input.IsArgument {
		location = syntax.ArgumentDefinitionUpper
	} else {
		location = syntax.InputFieldDefinitionUpper
	}
	if input.Parent == syntax.Empty {
		// Arguments of directive definitions lose their descriptions.
		description = syntax.Description{Kind: syntax.DescriptionAbsent}
	} else if audience == audienceRouter {
		b.ReportAll(error, hasError)
	}
	printer := b.printer(audience)
	printer.Description(description)
	printer.Output = append(printer.Output, names.Text(input.Name)...)
	printer.Output = append(printer.Output, ": "...)
	printer.OfType(input.OfType)
	if input.IncludesDefault && input.Default.Kind != syntax.ValueAbsent {
		printer.Output = append(printer.Output, " = "...)
		printer.Value(input.Default)
	}
	if input.Extras == merge.None && !b.marks.Inputs.Contains(int(position)) {
		return true
	}
	node := NewNode(input.Extras, location, b.marks.Inputs.Contains(int(position)))
	return b.PrintDirectives(audience, node, input.Parent != syntax.Empty, coordinates)
}

// Prints arguments on one line, or each on its own line if any of them contains a line break.
func (b *builder) PrintArguments(audience audience, arguments []uint32) bool {
	if len(arguments) == 0 {
		return true
	}
	start := len(b.printer(audience).Output)
	isValid := true
	for index, argument := range arguments {
		output := &b.printer(audience).Output
		if index == 0 {
			*output = append(*output, "("...)
		} else {
			*output = append(*output, ", "...)
		}
		// `&=` evaluates both sides, so every argument is printed.
		if !b.PrintInput(audience, argument) {
			isValid = false
		}
	}
	printer := b.printer(audience)
	printer.Output = append(printer.Output, ')')
	if bytes.IndexByte(printer.Output[start:], '\n') < 0 {
		return isValid
	}
	printer.Output = printer.Output[:start]
	printer.Output = append(printer.Output, "(\n"...)
	outer := printer.Indent
	indent := "    "
	if outer == "" {
		indent = "  "
	}
	printer.Indent = indent
	b.isSilent = true
	for index, argument := range arguments {
		output := &b.printer(audience).Output
		if index > 0 {
			*output = append(*output, '\n')
		}
		*output = append(*output, indent...)
		b.PrintInput(audience, argument)
	}
	b.isSilent = false
	printer = b.printer(audience)
	printer.Indent = outer
	printer.Output = append(printer.Output, '\n')
	printer.Output = append(printer.Output, outer...)
	printer.Output = append(printer.Output, ')')
	return isValid
}

// The names of the subgraphs in `all` that are not in `some`.
func (b *builder) missingSubgraphs(all []uint32, some merge.Instances) []string {
	var missing []string
	for _, subgraph := range all {
		isDefined := false
		for instance := range b.graph.InstancesOf(some) {
			if instance.Subgraph == subgraph {
				isDefined = true
				break
			}
		}
		if !isDefined {
			missing = append(missing, b.subgraphName(subgraph))
		}
	}
	return missing
}

func (b *builder) requiringSubgraphs(input *merge.MergedInput) []string {
	var requiring []string
	for instance := range b.graph.InstancesOf(input.Instances) {
		if instance.IsRequired {
			requiring = append(requiring, b.subgraphName(instance.Subgraph))
		}
	}
	return requiring
}

func (b *builder) RequiredInput(input *merge.MergedInput, all []uint32) messages.RequiredInputValue {
	return messages.RequiredInputValue{
		Name:              b.text(input.Name),
		RequiredSubgraphs: b.requiringSubgraphs(input),
		MissingSubgraphs:  b.missingSubgraphs(all, input.Instances),
	}
}

// Who defines an argument, input field or enum value.
func (b *builder) Definitions(instances merge.Instances) []merging.Definition {
	definitions := make([]merging.Definition, 0, instances.Count)
	for instance := range b.graph.InstancesOf(instances) {
		definitions = append(definitions, merging.Definition{Subgraph: instance.Subgraph, IsRequired: instance.IsRequired})
	}
	return definitions
}

func (b *builder) SubgraphsOf(instances merge.Instances) []uint32 {
	var subgraphs []uint32
	for instance := range b.graph.InstancesOf(instances) {
		subgraphs = append(subgraphs, instance.Subgraph)
	}
	return subgraphs
}

// Prints the arguments that all subgraphs with the field know, and returns them.
func (b *builder) PrintFieldArguments(field *merge.MergedField) []uint32 {
	graph := b.graph
	included := make([]uint32, 0, len(field.Arguments))
	var invalid []messages.RequiredInputValue
	if len(field.Arguments) == 0 {
		return included
	}
	holders := b.SubgraphsOf(field.Instances)
	verdicts := make([]merging.Verdict, 0, len(field.Arguments))
	for _, position := range field.Arguments {
		argument := &graph.Inputs[position]
		verdict := merging.MergeInput(b.Definitions(argument.Instances), holders)
		if !argument.DefinesContext && verdict == merging.VerdictKept {
			included = append(included, position)
		}
		verdicts = append(verdicts, verdict)
	}
	// Errors come in the order of the arguments, so those before the first error have to be printed first.
	var contextErrors []string
	for index := range min(len(field.Arguments), len(verdicts)) {
		position, verdict := field.Arguments[index], verdicts[index]
		argument := &graph.Inputs[position]
		if argument.DefinesContext {
			requiring := b.requiringSubgraphs(argument)
			if len(requiring) != 0 {
				var defining []string
				for instance := range graph.InstancesOf(argument.Instances) {
					if instance.DefinesContext {
						defining = append(defining, b.subgraphName(instance.Subgraph))
					}
				}
				coordinates := graph.InputCoordinates(b.names, position)
				contextErrors = append(contextErrors, messages.RequiredContextArgumentError(coordinates, defining, requiring))
			}
		} else if verdict == merging.VerdictConflict && argument.OfType.IsRequired() {
			// Otherwise the types couldn't be merged, which is an error already.
			invalid = append(invalid, b.RequiredInput(argument, holders))
		}
	}
	b.errors = append(b.errors, contextErrors...)
	b.PrintArguments(audienceRouter, included)
	if len(invalid) != 0 {
		coordinates := subgraph.Coordinates(b.names, field.Parent, field.Name)
		b.errors = append(b.errors, messages.InvalidRequiredInputValueError("field", coordinates, invalid, true))
	} else if len(included) != 0 {
		arguments := make([]syntax.Sym, 0, len(included))
		for _, position := range included {
			arguments = append(arguments, graph.Inputs[position].Name)
		}
		b.configuration(field.Parent, field.Name).Arguments = arguments
	}
	return included
}

// The arguments of a directive that all subgraphs with the directive know. `None` if they are invalid.
func (b *builder) DirectiveArguments(directive *merge.MergedDirective) ([]uint32, bool) {
	graph := b.graph
	var included []uint32
	var invalid []messages.RequiredInputValue
	for _, position := range directive.Arguments {
		argument := &graph.Inputs[position]
		switch merging.MergeInput(b.Definitions(argument.Instances), directive.Subgraphs) {
		case merging.VerdictKept:
			included = append(included, position)
		case merging.VerdictConflict:
			invalid = append(invalid, b.RequiredInput(argument, directive.Subgraphs))
		case merging.VerdictDropped:
		}
	}
	if len(invalid) == 0 {
		return included, true
	}
	name := "@" + b.text(directive.Name)
	b.errors = append(b.errors, messages.InvalidRequiredInputValueError("directive definition", name, invalid, true))
	return nil, false
}
