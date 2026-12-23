// Prints the types. Those that implement interfaces come last, because only then all fields are known.

package supergraph

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/merge"
	"github.com/wundergraph/cosmo/composition-go/merging"
	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// The members of a type as text, still without the type around them.
type body struct {
	router           string
	client           string
	hasClientMembers bool
}

// Types that concern directives and no data.
func isIgnored(name syntax.Sym) bool {
	switch name {
	case syntax.BooleanScalar,
		syntax.ContextFieldValue,
		syntax.CosmoStreamsDeliveryGuaranteeMode,
		syntax.CosmoStreamsDeliveryGuarantees,
		syntax.EdfsNatsStreamConfiguration,
		syntax.FederationPolicy,
		syntax.FieldSetScalar,
		syntax.IDScalar,
		syntax.IntScalar,
		syntax.FloatScalar,
		syntax.LinkImport,
		syntax.LinkPurpose,
		syntax.ScopeScalar,
		syntax.StringScalar,
		syntax.SubscriptionFieldCondition,
		syntax.SubscriptionFilterCondition,
		syntax.SubscriptionFilterValue:
		return true
	}
	return false
}

func isBaseScalar(name syntax.Sym) bool {
	switch name {
	case syntax.BooleanScalar, syntax.FloatScalar, syntax.IDScalar, syntax.IntScalar, syntax.StringScalar:
		return true
	}
	return false
}

func locationOf(kind syntax.Kind) syntax.Sym {
	switch kind {
	case syntax.KindEnum:
		return syntax.EnumUpper
	case syntax.KindInput:
		return syntax.InputObjectUpper
	case syntax.KindInterface:
		return syntax.InterfaceUpper
	case syntax.KindObject:
		return syntax.ObjectUpper
	case syntax.KindUnion:
		return syntax.UnionUpper
	default:
		return syntax.ScalarUpper
	}
}

func keywordOf(kind syntax.Kind) string {
	switch kind {
	case syntax.KindEnum:
		return "enum "
	case syntax.KindInput:
		return "input "
	case syntax.KindInterface:
		return "interface "
	case syntax.KindObject:
		return "type "
	case syntax.KindUnion:
		return "union "
	default:
		return "scalar "
	}
}

func (b *builder) PrintTypes() {
	type implementingType struct {
		position int
		body     body
	}
	var implementing []implementingType
	graph := b.graph
	for position := range graph.Types {
		merged := &graph.Types[position]
		if merged.Extension != subgraph.ExtensionNone {
			error := messages.NoBaseDefinitionForExtensionError(subgraph.KindName(merged.Kind), b.text(merged.Name))
			b.errors = append(b.errors, error)
		}
		isUsed := graph.OutputTypes.Contains(merged.Name)
		isIgnored := isIgnored(merged.Name) && (!isUsed || isBaseScalar(merged.Name))
		if isIgnored && (merged.Kind == syntax.KindEnum || merged.Kind == syntax.KindInput || merged.Kind == syntax.KindScalar) {
			continue
		}
		body, ok := b.takeBody(merged)
		if !ok {
			continue
		}
		if (merged.Kind == syntax.KindObject || merged.Kind == syntax.KindInterface) && !merged.Names.IsEmpty() {
			implementing = append(implementing, implementingType{position, body})
			continue
		}
		b.printType(position, merged, &body)
	}
	for _, entry := range implementing {
		position, body := entry.position, entry.body
		b.CheckImplementations(position)
		b.printType(position, &graph.Types[position], &body)
	}
}

// Prints the members to the end of both schemas and cuts them off again. `None` if the type is invalid.
func (b *builder) takeBody(merged *merge.MergedType) (body, bool) {
	router, client := len(b.router.Output), len(b.client.Output)
	b.router.Indent = "  "
	b.client.Indent = "  "
	var isValid bool
	switch merged.Kind {
	case syntax.KindEnum:
		b.printValues(merged)
		isValid = true
	case syntax.KindInput:
		isValid = b.printInputFields(merged)
	case syntax.KindObject, syntax.KindInterface:
		b.printFields(merged)
		isValid = true
	default:
		isValid = true
	}
	b.router.Indent = ""
	b.client.Indent = ""
	body := body{
		router:           string(b.router.Output[router:]),
		client:           string(b.client.Output[client:]),
		hasClientMembers: len(b.client.Output) > client,
	}
	b.router.Output = b.router.Output[:router]
	b.client.Output = b.client.Output[:client]
	return body, isValid
}

func (b *builder) printType(position int, merged *merge.MergedType, body *body) {
	name := b.text(merged.Name)
	description, error, hasError := b.Description(merged.Extras, merged.Description, func() string { return name })
	b.ReportAll(error, hasError)
	b.printHead(audienceRouter, position, merged, description)
	b.router.Output = append(b.router.Output, body.router...)
	if len(body.router) != 0 {
		b.router.Output = append(b.router.Output, "\n}"...)
	}
	isQuery := merged.Name == syntax.DefaultQuery
	isImplementing := (merged.Kind == syntax.KindObject || merged.Kind == syntax.KindInterface) && !merged.Names.IsEmpty()
	if b.isTypeHidden(position) {
		if isQuery && !isImplementing {
			b.errors = append(b.errors, messages.InaccessibleQueryRootTypeError)
		} else {
			b.CheckReferences(merged)
		}
		return
	}
	var child string
	switch merged.Kind {
	case syntax.KindEnum:
		child = "Enum Value"
	case syntax.KindInput:
		child = "Input field"
	case syntax.KindUnion:
		child = "union member type"
	default:
		child = "field"
	}
	var isEmpty bool
	switch merged.Kind {
	case syntax.KindScalar:
		isEmpty = false
	case syntax.KindUnion:
		isEmpty = true
		for _, member := range merged.Names.AsSlice() {
			if !b.isTypeNameHidden(member) {
				isEmpty = false
				break
			}
		}
	default:
		isEmpty = !body.hasClientMembers && !isImplementing
	}
	if isEmpty {
		if isQuery {
			b.errors = append(b.errors, messages.NoQueryRootTypeError(false))
		} else {
			b.errors = append(b.errors, messages.AllChildDefinitionsAreInaccessibleError(subgraph.KindName(merged.Kind), name, child))
		}
		return
	}
	b.printHead(audienceClient, position, merged, description)
	b.client.Output = append(reserve(b.client.Output, len(body.client)), body.client...)
	if len(body.client) != 0 {
		b.client.Output = append(b.client.Output, "\n}"...)
	}
}

// Everything up to the members.
func (b *builder) printHead(audience audience, position int, merged *merge.MergedType, description syntax.Description) {
	b.separate(audience)
	name := b.text(merged.Name)
	var names []syntax.Sym
	switch audience {
	case audienceRouter:
		names = slices.Clone(merged.Names.AsSlice())
	default:
		for _, name := range merged.Names.AsSlice() {
			if !b.isTypeNameHidden(name) {
				names = append(names, name)
			}
		}
	}
	printer := b.printer(audience)
	printer.Description(description)
	printer.Output = append(printer.Output, keywordOf(merged.Kind)...)
	printer.Output = append(printer.Output, name...)
	if merged.Kind != syntax.KindUnion && len(names) != 0 {
		printer.Output = append(printer.Output, " implements "...)
		printer.JoinedNames(names, " & ")
	}
	node := NewNode(merged.Extras, locationOf(merged.Kind), b.marks.Types.Contains(position))
	if merged.Kind != syntax.KindInput && merged.Kind != syntax.KindUnion {
		if requirement, ok := b.graph.Authorization.OfType(merged.Name); ok {
			node.RequiresAuthentication = requirement.NeedsAuthentication
			node.Scopes = requirement.Scopes
		}
	}
	b.PrintDirectives(audience, node, false, func() string { return name })
	if merged.Kind == syntax.KindUnion && len(names) != 0 {
		printer := b.printer(audience)
		printer.Output = append(printer.Output, " = "...)
		printer.JoinedNames(names, " | ")
	}
}

// Starts a member. `start` is where the members of the type begin.
func (b *builder) beginMember(audience audience, start int) {
	output := &b.printer(audience).Output
	if len(*output) == start {
		*output = append(*output, " {\n  "...)
	} else {
		*output = append(*output, "\n  "...)
	}
}

func (b *builder) printValues(merged *merge.MergedType) {
	graph := b.graph
	isInput := graph.InputTypes.Contains(merged.Name)
	isOutput := graph.OutputTypes.Contains(merged.Name)
	holders := b.SubgraphsOf(merged.Instances)
	router, client := len(b.router.Output), len(b.client.Output)
	var inconsistent []uint32
	for _, position := range merged.Children {
		value := &graph.Values[position]
		isMarked := b.marks.Values.Contains(int(position))
		isHidden := isMarked || value.IsInaccessible
		verdict := merging.MergeValue(b.Definitions(value.Instances), holders, isInput, isOutput)
		place := func() string { return subgraph.Coordinates(b.names, value.Parent, value.Name) }
		description, error, hasError := b.Description(value.Extras, value.Description, place)
		b.ReportAll(error, hasError)
		node := NewNode(value.Extras, syntax.EnumValueUpper, isMarked)
		before := len(b.router.Output)
		name := b.text(value.Name)
		b.beginMember(audienceRouter, router)
		b.router.Description(description)
		b.router.Output = append(b.router.Output, name...)
		names := b.names
		if !b.PrintDirectives(audienceRouter, node, false, func() string { return subgraph.Coordinates(names, value.Parent, value.Name) }) {
			b.router.Output = b.router.Output[:before]
			continue
		}
		if verdict == merging.VerdictDropped {
			b.router.Output = b.router.Output[:before]
			continue
		}
		if isHidden {
			continue
		}
		if verdict == merging.VerdictConflict {
			inconsistent = append(inconsistent, position)
		}
		b.beginMember(audienceClient, client)
		b.client.Description(description)
		b.client.Output = append(b.client.Output, name...)
		b.PrintDirectives(audienceClient, node, false, func() string { return "" })
	}
	if len(inconsistent) != 0 {
		b.reportSharedEnum(merged, inconsistent)
	}
}

func (b *builder) reportSharedEnum(merged *merge.MergedType, inconsistent []uint32) {
	var missing []messages.Pair[string, []string]
	subgraphs := b.SubgraphsOf(merged.Instances)
	for _, subgraph := range subgraphs {
		var values []string
		for _, value := range inconsistent {
			value := &b.graph.Values[value]
			isDefined := false
			for instance := range b.graph.InstancesOf(value.Instances) {
				if instance.Subgraph == subgraph {
					isDefined = true
					break
				}
			}
			if !isDefined {
				values = append(values, b.text(value.Name))
			}
		}
		if len(values) != 0 {
			missing = append(missing, messages.Pair[string, []string]{First: b.subgraphName(subgraph), Second: values})
		}
	}
	inputs, outputs := b.EnumUses(merged.Name, true), b.EnumUses(merged.Name, false)
	listed := func(uses []messages.Pair[uint32, []string]) []messages.Pair[uint32, []string] {
		var listed []messages.Pair[uint32, []string]
		for _, subgraph := range subgraphs {
			for _, use := range uses {
				if use.First == subgraph {
					listed = append(listed, messages.Pair[uint32, []string]{First: subgraph, Second: slices.Clone(use.Second)})
					break
				}
			}
		}
		return listed
	}
	inputs, outputs = listed(inputs), listed(outputs)
	error := messages.IncompatibleSharedEnumError(
		b.namedUses(inputs),
		missing,
		b.namedUses(outputs),
		b.text(merged.Name),
	)
	b.errors = append(b.errors, error)
}

func (b *builder) namedUses(uses []messages.Pair[uint32, []string]) []messages.Pair[string, []string] {
	var named []messages.Pair[string, []string]
	for _, use := range uses {
		named = append(named, messages.Pair[string, []string]{First: b.subgraphName(use.First), Second: use.Second})
	}
	return named
}

// Returns false if the type is invalid.
func (b *builder) printInputFields(merged *merge.MergedType) bool {
	graph := b.graph
	router, client := len(b.router.Output), len(b.client.Output)
	var required []string
	var invalid []messages.RequiredInputValue
	var included []syntax.Sym
	holders := b.SubgraphsOf(merged.Instances)
	for _, position := range merged.Children {
		input := &graph.Inputs[position]
		if input.OfType.IsRequired() {
			required = append(required, b.text(input.Name))
		}
		switch merging.MergeInput(b.Definitions(input.Instances), holders) {
		case merging.VerdictKept:
		case merging.VerdictConflict:
			// Otherwise the types couldn't be merged, which is an error already.
			if input.OfType.IsRequired() {
				invalid = append(invalid, b.RequiredInput(input, holders))
			}
			continue
		case merging.VerdictDropped:
			continue
		}
		before := len(b.router.Output)
		b.beginMember(audienceRouter, router)
		if b.PrintInput(audienceRouter, position) {
			included = append(included, input.Name)
		} else {
			b.router.Output = b.router.Output[:before]
		}
		if !b.isInputHidden(position) {
			b.beginMember(audienceClient, client)
			b.PrintInput(audienceClient, position)
		}
	}
	name := b.text(merged.Name)
	if len(invalid) != 0 {
		b.errors = append(b.errors, messages.InvalidRequiredInputValueError("Input Object", name, invalid, false))
		return false
	}
	extras, hasExtras := graph.ExtrasOf(merged.Extras)
	isOneOf := hasExtras &&
		slices.ContainsFunc(extras.Directives, func(directive merge.DirectiveUses) bool { return directive.Name == syntax.OneOf })
	if isOneOf {
		if len(required) != 0 {
			b.errors = append(b.errors, messages.OneOfRequiredFieldsError(required, name))
			return false
		}
		if len(included) == 1 {
			field := b.text(included[0])
			b.warn(messages.SingleFederatedInputFieldOneOfWarning(field, name))
		}
	}
	return true
}

func (b *builder) printFields(merged *merge.MergedType) {
	graph := b.graph
	isObject := merged.Kind == syntax.KindObject
	isQuery := merged.Name == syntax.DefaultQuery
	authorization, hasAuthorization := graph.Authorization.Types.Get(merged.Name)
	var sharingErrors SharingErrors
	router, client := len(b.router.Output), len(b.client.Output)
	for _, child := range merged.Children {
		field := &graph.Fields[child]
		isMarked := b.marks.Fields.Contains(int(child))
		name := b.text(field.Name)
		names := b.names
		place := func() string { return subgraph.Coordinates(names, field.Parent, field.Name) }
		before := len(b.router.Output)
		b.beginMember(audienceRouter, router)
		start := len(b.router.Output)
		description, error, hasError := b.Description(field.Extras, field.Description, place)
		b.router.Description(description)
		b.router.Output = append(b.router.Output, name...)
		arguments := b.PrintFieldArguments(field)
		if isObject {
			b.CheckSharing(child, field, &sharingErrors)
		}
		fieldExtras, hasFieldExtras := graph.ExtrasOf(field.Extras)
		hasDirectives := hasFieldExtras && len(fieldExtras.Directives) != 0
		var nullLevels uint32
		var hasNullLevels bool
		if hasDirectives {
			nullLevels, hasNullLevels = b.CheckNullLevels(field)
		}
		b.ReportAll(error, hasError)
		b.router.Output = append(b.router.Output, ": "...)
		b.router.OfType(field.OfType)
		node := NewNode(field.Extras, syntax.FieldDefinitionUpper, isMarked)
		node.NullLevels, node.HasNullLevels = nullLevels, hasNullLevels
		if hasAuthorization {
			if place, ok := authorization.Fields.Get(field.Name); ok {
				requirement := &graph.Authorization.Places.Own[*place]
				node.RequiresAuthentication = requirement.NeedsAuthentication
				node.Scopes = requirement.Scopes
			}
		}
		isValid := b.PrintDirectives(audienceRouter, node, true, place)
		if !b.isFieldHidden(child) {
			if isQuery {
				b.CheckCacheTags(field)
			}
			b.beginMember(audienceClient, client)
			if isValid && b.isPublic(node, arguments) {
				b.client.Output = append(b.client.Output, b.router.Output[start:]...)
			} else {
				b.printClientField(field, description, arguments, node)
			}
		}
		if !isValid {
			b.router.Output = b.router.Output[:before]
		}
	}
	if isObject {
		b.ReportSharing(merged, &sharingErrors)
	}
}

// Whether clients see a field as it is.
func (b *builder) isPublic(node Node, arguments []uint32) bool {
	return node.Extras == merge.None &&
		!node.RequiresAuthentication &&
		len(node.Scopes) == 0 &&
		!slices.ContainsFunc(arguments, func(argument uint32) bool {
			return !(b.graph.Inputs[argument].Extras == merge.None && !b.marks.Inputs.Contains(int(argument)))
		})
}

func (b *builder) printClientField(
	field *merge.MergedField,
	description syntax.Description,
	arguments []uint32,
	node Node,
) {
	b.client.Description(description)
	name := b.text(field.Name)
	b.client.Output = append(b.client.Output, name...)
	var visible []uint32
	for _, argument := range arguments {
		if !b.isInputHidden(argument) {
			visible = append(visible, argument)
		}
	}
	b.PrintArguments(audienceClient, visible)
	b.client.Output = append(b.client.Output, ": "...)
	b.client.OfType(field.OfType)
	b.PrintDirectives(audienceClient, node, false, func() string { return "" })
}
