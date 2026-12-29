// Event-driven subgraphs: fields that publish to or subscribe to Kafka, NATS or Redis.
package normalize

import (
	"slices"
	"strings"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

const defaultThreshold float64 = 30.0
const maxThreshold float64 = 2147483647.0

func pushNew_(names *[]syntax.Sym, name syntax.Sym) {
	if !slices.Contains(*names, name) {
		*names = append(*names, name)
	}
}

// The text of a string that isn't empty.
func filledString(value syntax.Value) (syntax.Sym, bool) {
	text, ok := subgraph.StringOf(value)
	if ok && text != syntax.Empty {
		return text, true
	}
	return 0, false
}

// The names in every `{{ args.name }}` of a template.
func templateReferences(template string) []string {
	var references []string
	rest := template
	for {
		open := strings.Index(rest, "{{")
		if open < 0 {
			break
		}
		rest = rest[open+1:]
		inside := strings.TrimLeftFunc(rest[1:], subgraph.IsSpace)
		reference, ok := strings.CutPrefix(inside, "args.")
		if !ok {
			continue
		}
		isName := func(b byte) bool {
			return ('0' <= b && b <= '9') || ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z') || b == '_'
		}
		length := 0
		for length < len(reference) && isName(reference[length]) {
			length += 1
		}
		after := strings.TrimLeftFunc(reference[length:], subgraph.IsSpace)
		if length > 0 && strings.HasPrefix(after, "}}") {
			references = append(references, reference[:length])
			rest = after[2:]
		}
	}
	return references
}

// Where the subjects of an event stand.
type source struct {
	provider subgraph.Provider
	action   syntax.Sym
	argument syntax.Sym
	isList   bool
}

func sourceOf(directive syntax.Sym) source {
	switch directive {
	case syntax.EdfsKafkaPublish:
		return source{subgraph.ProviderKafka, syntax.Publish, syntax.Topic, false}
	case syntax.EdfsKafkaSubscribe:
		return source{subgraph.ProviderKafka, syntax.Subscribe, syntax.Topics, true}
	case syntax.EdfsNatsPublish:
		return source{subgraph.ProviderNats, syntax.Publish, syntax.Subject, false}
	case syntax.EdfsNatsRequest:
		return source{subgraph.ProviderNats, syntax.Request, syntax.Subject, false}
	case syntax.EdfsNatsSubscribe:
		return source{subgraph.ProviderNats, syntax.Subscribe, syntax.Subjects, true}
	case syntax.EdfsRedisPublish:
		return source{subgraph.ProviderRedis, syntax.Publish, syntax.Channel, false}
	default:
		return source{subgraph.ProviderRedis, syntax.Subscribe, syntax.Channels, true}
	}
}

func (n *Normalizer) ValidateSubscriptionFilterLocation(node *syntax.Member, federatedParent syntax.Sym) {
	if !subgraph.Has(node.Known, syntax.SubscriptionFilter) {
		return
	}
	if operation, ok := n.Out.OperationOf(federatedParent); !ok || operation != subgraph.OperationSubscription {
		coordinates := n.Coordinates(federatedParent, node.Name)
		n.Errors = append(n.Errors, messages.InvalidSubscriptionFilterLocationError(coordinates))
	}
}

func (n *Normalizer) CollectEvents(field *subgraph.Field) {
	for position := int(field.Node.Directives.Start); position < int(field.Node.Directives.End); position++ {
		directive := n.Ast.Directives[position]
		if !subgraph.IsEventDirective(directive.Name) {
			continue
		}
		var messages_ []string
		event := n.readEvent(field, &directive, &messages_)
		if len(messages_) == 0 {
			events := n.Events.Entry(field.FederatedParent)
			*events = append(*events, event)
			continue
		}
		error_ := messages.InvalidEventDirectiveError(
			n.Text(directive.Name),
			n.Coordinates(field.FederatedParent, field.Node.Name),
			messages_,
		)
		n.Errors = append(n.Errors, error_)
	}
}

func (n *Normalizer) readEvent(field *subgraph.Field, directive *syntax.Directive, messages_ *[]string) subgraph.Event {
	source := sourceOf(directive.Name)
	event := subgraph.Event{
		Field:      field.Node.Name,
		Provider:   source.provider,
		ProviderID: syntax.Default,
		Action:     source.action,
		Targets:    nil,
		HasStream:  false,
		HasCursor:  false,
	}
	stream := subgraph.StreamConfiguration{
		ConsumerInactiveThreshold: defaultThreshold,
		ConsumerName:              syntax.Empty,
		StreamName:                syntax.Empty,
	}
	for position := int(directive.Arguments.Start); position < int(directive.Arguments.End); position++ {
		argument := n.Ast.Arguments[position]
		switch {
		case argument.Name == syntax.ProviderID:
			if providerID, ok := filledString(argument.Value); ok {
				event.ProviderID = providerID
			} else {
				*messages_ = append(*messages_, messages.InvalidEventProviderIDErrorMessage)
			}
		case argument.Name == syntax.StreamConfiguration && directive.Name == syntax.EdfsNatsSubscribe:
			n.readStreamConfiguration(argument.Value, &stream, messages_)
		case argument.Name == syntax.DeliveryGuarantees && directive.Name == syntax.EdfsKafkaSubscribe:
			event.HasCursor = n.readDeliveryGuarantees(argument.Value, messages_)
		case argument.Name == source.argument:
			n.readTargets(field, &argument, source.isList, &event.Targets, messages_)
		}
	}
	if directive.Name == syntax.EdfsNatsSubscribe && len(*messages_) == 0 {
		n.limitThreshold(&stream)
		if stream.ConsumerName != syntax.Empty && stream.StreamName != syntax.Empty {
			event.Stream = stream
			event.HasStream = true
		}
	}
	return event
}

func (n *Normalizer) limitThreshold(stream *subgraph.StreamConfiguration) {
	if stream.ConsumerInactiveThreshold < 0.0 {
		stream.ConsumerInactiveThreshold = defaultThreshold
		n.Warn(messages.ConsumerInactiveThresholdInvalidValueWarning("The value has been set to 30."))
	} else if stream.ConsumerInactiveThreshold > maxThreshold {
		stream.ConsumerInactiveThreshold = 0.0
		n.Warn(messages.ConsumerInactiveThresholdInvalidValueWarning(
			"The value has been set to 0. This means the consumer will remain indefinitely active until its manual deletion.",
		))
	}
}

func (n *Normalizer) readTargets(
	field *subgraph.Field,
	argument *syntax.Argument,
	isList bool,
	targets *[]syntax.Sym,
	messages_ *[]string,
) {
	name := n.Text(argument.Name)
	if !isList {
		if target, ok := filledString(argument.Value); ok {
			n.checkTemplate(field, target, messages_)
			*targets = append(*targets, target)
		} else {
			*messages_ = append(*messages_, messages.InvalidEventSubjectErrorMessage(name))
		}
		return
	}
	if argument.Value.Kind != syntax.ValueList {
		*messages_ = append(*messages_, messages.InvalidEventSubjectsErrorMessage(name))
		return
	}
	for _, item := range n.Ast.ItemsOf(argument.Value.Span) {
		target, ok := filledString(item)
		if !ok {
			*messages_ = append(*messages_, messages.InvalidEventSubjectsItemErrorMessage(name))
			return
		}
		n.checkTemplate(field, target, messages_)
		*targets = append(*targets, target)
	}
}

// A template may only refer to arguments of its field.
func (n *Normalizer) checkTemplate(field *subgraph.Field, template syntax.Sym, messages_ *[]string) {
	arguments := n.Ast.MembersOf(field.Node.Arguments)
	var undefined []string
	for _, reference := range templateReferences(n.Text(template)) {
		isDefined := slices.ContainsFunc(arguments, func(argument syntax.Member) bool { return n.Text(argument.Name) == reference })
		if !isDefined && !slices.Contains(undefined, reference) {
			undefined = append(undefined, reference)
			*messages_ = append(*messages_, messages.UndefinedEventSubjectsArgumentErrorMessage(reference))
		}
	}
}

// Returns whether the mode is `CURSOR`.
func (n *Normalizer) readDeliveryGuarantees(value syntax.Value, messages_ *[]string) bool {
	n.UsesDeliveryGuarantees = true
	if value.Kind != syntax.ValueObject {
		return false
	}
	fields := value.Span
	var mode syntax.Sym
	hasMode := false
	var invalidMode string
	hasInvalidMode := false
	var duplicates []syntax.Sym
	var invalid []syntax.Sym
	for _, field := range n.Ast.ArgumentsOf(fields) {
		if field.Name != syntax.Mode {
			pushNew_(&invalid, field.Name)
		} else if hasMode || hasInvalidMode {
			pushNew_(&duplicates, field.Name)
		} else if field.Value.Kind == syntax.ValueEnum && (field.Value.Sym == syntax.OffUpper || field.Value.Sym == syntax.CursorUpper) {
			mode, hasMode = field.Value.Sym, true
		} else {
			invalidMode, hasInvalidMode = PrintValue(n.Ast, n.Names, field.Value), true
		}
	}
	if len(duplicates) == 0 && len(invalid) == 0 && !hasInvalidMode {
		return hasMode && mode == syntax.CursorUpper
	}
	*messages_ = append(*messages_, messages.InvalidDeliveryGuaranteesInputFieldsErrorMessage(
		subgraph.Texts(n.Names, duplicates),
		subgraph.Texts(n.Names, invalid),
		invalidMode,
		hasInvalidMode,
	))
	return false
}

func (n *Normalizer) readStreamConfiguration(
	value syntax.Value,
	stream *subgraph.StreamConfiguration,
	messages_ *[]string,
) {
	n.UsesStreamConfiguration = true
	if value.Kind != syntax.ValueObject || value.Span.IsEmpty() {
		*messages_ = append(*messages_, messages.InvalidNatsStreamInputErrorMessage)
		return
	}
	fields := value.Span
	isValid := true
	var defined []syntax.Sym
	var unknown []syntax.Sym
	var duplicates []syntax.Sym
	var invalid []syntax.Sym
	for _, field := range n.Ast.ArgumentsOf(fields) {
		name := field.Name
		if !(name == syntax.ConsumerInactiveThreshold || name == syntax.ConsumerName || name == syntax.StreamName) {
			pushNew_(&unknown, name)
			continue
		}
		if slices.Contains(defined, name) {
			pushNew_(&duplicates, name)
			continue
		}
		defined = append(defined, name)
		switch {
		case name == syntax.ConsumerInactiveThreshold && field.Value.Kind == syntax.ValueInt:
			stream.ConsumerInactiveThreshold = subgraph.Integer(n.Text(field.Value.Sym))
		case name == syntax.ConsumerInactiveThreshold:
			*messages_ = append(*messages_, messages.InvalidArgumentValueErrorMessage(
				PrintValue(n.Ast, n.Names, field.Value),
				"edfs__NatsStreamConfiguration",
				"consumerInactiveThreshold",
				"Int",
			))
			isValid = false
		default:
			text, ok := filledString(field.Value)
			switch {
			case ok && name == syntax.ConsumerName:
				stream.ConsumerName = text
			case ok:
				stream.StreamName = text
			default:
				pushNew_(&invalid, name)
			}
		}
	}
	missing := []syntax.Sym{syntax.ConsumerName, syntax.StreamName}
	missing = slices.DeleteFunc(missing, func(name syntax.Sym) bool { return slices.Contains(defined, name) })
	isValid = isValid && (len(unknown) == 0 && len(duplicates) == 0 && len(invalid) == 0)
	if !isValid || len(missing) != 0 {
		*messages_ = append(*messages_, messages.InvalidNatsStreamInputFieldsErrorMessage(
			subgraph.Texts(n.Names, missing),
			subgraph.Texts(n.Names, duplicates),
			subgraph.Texts(n.Names, invalid),
			subgraph.Texts(n.Names, unknown),
		))
	}
}

func (n *Normalizer) ValidateEventDrivenSubgraph() {
	findings := findings{}
	for position := range len(n.Out.Types) {
		definition := n.Out.Types[position]
		isCheckedElsewhere :=
			definition.Name == syntax.EdfsPublishResult || definition.Name == syntax.EdfsNatsStreamConfiguration
		if isCheckedElsewhere || definition.Kind != syntax.KindObject {
			continue
		}
		if definition.IsRoot {
			n.checkRootType(&definition, &findings)
			continue
		}
		if keyFields, ok := n.KeyFields.Get(definition.Name); ok {
			n.checkEntity(&definition, keyFields, &findings)
		} else {
			findings.nonEntities = append(findings.nonEntities, definition.Name)
		}
	}
	var messages_ []string
	if !n.isPublishResultValid() {
		messages_ = append(messages_, messages.InvalidEdfsPublishResultObjectErrorMessage)
	}
	if subgraph.Has(n.EventDirectives, syntax.EdfsNatsSubscribe) {
		if n.UsesStreamConfiguration && !n.isStreamConfigurationValid() {
			messages_ = append(messages_, messages.InvalidNatsStreamConfigurationDefinitionErrorMessage)
		}
		n.removeType(syntax.EdfsNatsStreamConfiguration)
	}
	if subgraph.Has(n.EventDirectives, syntax.EdfsKafkaSubscribe) {
		if n.UsesDeliveryGuarantees && !n.areDeliveryGuaranteesValid() {
			messages_ = append(messages_, messages.InvalidDeliveryGuaranteesDefinitionErrorMessage)
		}
		if n.UsesDeliveryGuarantees && !n.isDeliveryGuaranteeModeValid() {
			messages_ = append(messages_, messages.InvalidDeliveryGuaranteeModeDefinitionErrorMessage)
		}
		n.removeType(syntax.CosmoStreamsDeliveryGuarantees)
		n.removeType(syntax.CosmoStreamsDeliveryGuaranteeMode)
	}
	n.report(findings, messages_)
}

func (n *Normalizer) report(findings findings, messages_ []string) {
	borrowed := func(pairs []textPair) []messages.Pair[string, string] {
		result := make([]messages.Pair[string, string], 0, len(pairs))
		for _, pair := range pairs {
			result = append(result, messages.Pair[string, string]{First: pair.first, Second: pair.second})
		}
		return result
	}
	if len(findings.rootFields) != 0 {
		fields := make([]messages.Pair[string, []string], 0, len(findings.rootFields))
		for _, rootField := range findings.rootFields {
			fields = append(fields, messages.Pair[string, []string]{First: rootField.coordinates, Second: subgraph.Texts(n.Names, rootField.directives)})
		}
		messages_ = append(messages_, messages.InvalidRootTypeFieldEventsDirectivesErrorMessage(fields))
	}
	if len(findings.mutationTypes) != 0 {
		messages_ = append(messages_, messages.InvalidEventDrivenMutationResponseTypeErrorMessage(borrowed(
			findings.mutationTypes,
		)))
	}
	if len(findings.responseTypes) != 0 {
		messages_ = append(messages_, messages.InvalidRootTypeFieldResponseTypesEventDrivenErrorMessage(borrowed(
			findings.responseTypes,
		)))
	}
	if len(findings.resolvableKeys) != 0 {
		keys := make([]messages.Pair[string, []string], 0, len(findings.resolvableKeys))
		for _, entityKeys := range findings.resolvableKeys {
			keys = append(keys, messages.Pair[string, []string]{First: n.Names.Text(entityKeys.entity), Second: subgraph.Texts(n.Names, entityKeys.keys)})
		}
		messages_ = append(messages_, messages.InvalidKeyFieldSetsEventDrivenErrorMessage(keys))
	}
	if len(findings.nonExternalKeyFields) != 0 {
		messages_ = append(messages_, messages.NonExternalKeyFieldNamesEventDrivenErrorMessage(borrowed(
			findings.nonExternalKeyFields,
		)))
	}
	if len(findings.nonKeyFields) != 0 {
		messages_ = append(messages_, messages.NonKeyFieldNamesEventDrivenErrorMessage(borrowed(findings.nonKeyFields)))
	}
	if len(findings.nonEntities) != 0 {
		types := subgraph.Texts(n.Names, findings.nonEntities)
		messages_ = append(messages_, messages.NonKeyComposingObjectTypeNamesEventDrivenErrorMessage(types))
	}
	if len(messages_) != 0 {
		n.Errors = append(n.Errors, messages.InvalidEventDrivenGraphError(messages_))
	}
}

func (n *Normalizer) checkRootType(definition *subgraph.TypeDef, findings *findings) {
	operation, ok := n.Out.OperationOf(definition.Name)
	if !ok {
		return
	}
	isValid := func(directive syntax.Sym) bool {
		switch operation {
		case subgraph.OperationMutation:
			return directive == syntax.EdfsKafkaPublish ||
				directive == syntax.EdfsNatsPublish ||
				directive == syntax.EdfsNatsRequest ||
				directive == syntax.EdfsRedisPublish
		case subgraph.OperationQuery:
			return directive == syntax.EdfsNatsRequest
		default:
			return directive == syntax.EdfsKafkaSubscribe || directive == syntax.EdfsNatsSubscribe || directive == syntax.EdfsRedisSubscribe
		}
	}
	for _, field := range n.Out.Fields[definition.Children.Start:definition.Children.End] {
		coordinates := n.Coordinates(field.Parent, field.Node.Name)
		var defined []syntax.Sym
		for directive := syntax.EdfsKafkaPublish; directive <= syntax.EdfsRedisSubscribe; directive++ {
			if subgraph.Has(field.Node.Known, directive) {
				defined = append(defined, directive)
			}
		}
		var invalid []syntax.Sym
		for _, directive := range defined {
			if !isValid(directive) {
				invalid = append(invalid, directive)
			}
		}
		if len(defined) == 0 || len(invalid) != 0 {
			findings.rootFields = append(findings.rootFields, rootField{coordinates: coordinates, directives: invalid})
		}
		ofType := field.Node.OfType
		isSingleRequired := ofType.Lists == 0 && ofType.IsRequired()
		if operation == subgraph.OperationMutation {
			if !isSingleRequired || ofType.Name != syntax.EdfsPublishResult {
				findings.mutationTypes = append(findings.mutationTypes, textPair{coordinates, n.TypeText(ofType)})
			}
			continue
		}
		var returnsEntity bool
		if types, ok := n.Out.ConcreteTypes.Get(ofType.Name); ok {
			returnsEntity = slices.ContainsFunc(types.AsSlice(), func(name syntax.Sym) bool { return n.Out.Keys.Contains(name) })
		} else {
			returnsEntity = n.Out.Keys.Contains(ofType.Name)
		}
		if !returnsEntity || !isSingleRequired {
			findings.responseTypes = append(findings.responseTypes, textPair{coordinates, n.TypeText(ofType)})
		}
	}
}

// Entities of an event-driven subgraph are stubs: external key fields and nothing else.
func (n *Normalizer) checkEntity(definition *subgraph.TypeDef, keyFields *subgraph.SymSet, findings *findings) {
	if keys, ok := n.Out.Keys.Get(definition.Name); ok {
		var resolvable []syntax.Sym
		for _, key := range *keys {
			if !key.IsUnresolvable {
				resolvable = append(resolvable, key.Normalized)
			}
		}
		if len(resolvable) != 0 {
			findings.resolvableKeys = append(findings.resolvableKeys, entityKeys{entity: definition.Name, keys: resolvable})
		}
	}
	for _, field := range n.Out.Fields[definition.Children.Start:definition.Children.End] {
		name := field.Node.Name
		finding := textPair{n.Coordinates(field.Parent, name), n.Text(name)}
		if !keyFields.Contains(name) {
			findings.nonKeyFields = append(findings.nonKeyFields, finding)
		} else if !field.IsExternal {
			findings.nonExternalKeyFields = append(findings.nonExternalKeyFields, finding)
		}
	}
}

func (n *Normalizer) isPublishResultValid() bool {
	definition, ok := n.TypeNamed(syntax.EdfsPublishResult)
	if !ok {
		return true
	}
	if definition.Kind != syntax.KindObject {
		return false
	}
	fields := n.Out.Fields[definition.Children.Start:definition.Children.End]
	if len(fields) == 1 {
		field := &fields[0]
		return field.Node.Name == syntax.Success &&
			field.Node.Arguments.IsEmpty() &&
			n.TypeText(field.Node.OfType) == "Boolean!"
	}
	return false
}

func (n *Normalizer) inputFields(name syntax.Sym) ([]syntax.Member, bool) {
	definition, ok := n.TypeNamed(name)
	if !ok {
		return nil, false
	}
	if definition.Kind == syntax.KindInput {
		return n.Ast.MembersOf(definition.Children), true
	}
	return []syntax.Member{}, true
}

func (n *Normalizer) isStreamConfigurationValid() bool {
	fields, ok := n.inputFields(syntax.EdfsNatsStreamConfiguration)
	if !ok {
		return true
	}
	if len(fields) != 3 {
		return false
	}
	for _, field := range fields {
		ofType := n.TypeText(field.OfType)
		var isValid bool
		switch field.Name {
		case syntax.ConsumerInactiveThreshold:
			isDefault := field.Default.Kind == syntax.ValueInt && n.Text(field.Default.Sym) == "30"
			isValid = ofType == "Int!" && isDefault
		case syntax.ConsumerName, syntax.StreamName:
			isValid = ofType == "String!"
		default:
			isValid = false
		}
		if !isValid {
			return false
		}
	}
	return true
}

func (n *Normalizer) areDeliveryGuaranteesValid() bool {
	fields, ok := n.inputFields(syntax.CosmoStreamsDeliveryGuarantees)
	switch {
	case !ok:
		return true
	case len(fields) == 1:
		field := &fields[0]
		return field.Name == syntax.Mode &&
			n.TypeText(field.OfType) == "cosmoStreams__DeliveryGuaranteeMode!" &&
			field.Default.Kind == syntax.ValueEnum && field.Default.Sym == syntax.OffUpper
	default:
		return false
	}
}

func (n *Normalizer) isDeliveryGuaranteeModeValid() bool {
	definition, ok := n.TypeNamed(syntax.CosmoStreamsDeliveryGuaranteeMode)
	if !ok {
		return true
	}
	values := n.Ast.MembersOf(definition.Children)
	defines := func(name syntax.Sym) bool {
		return slices.ContainsFunc(values, func(value syntax.Member) bool { return value.Name == name })
	}
	return definition.Kind == syntax.KindEnum &&
		len(values) == 2 &&
		defines(syntax.OffUpper) &&
		defines(syntax.CursorUpper)
}

// Leaves out a type that federation must not see.
func (n *Normalizer) removeType(name syntax.Sym) {
	if position, ok := n.Types.Get(name); ok {
		n.Out.Types[position].Extension = subgraph.ExtensionRemoved
	}
}

// Coordinates and the directives that don't belong there.
type rootField struct {
	coordinates string
	directives  []syntax.Sym
}

// Two texts, a pair in the Rattle code.
type textPair struct {
	first  string
	second string
}

// An entity and the normalized field sets of its keys, a pair in the Rattle code.
type entityKeys struct {
	entity syntax.Sym
	keys   []syntax.Sym
}

type findings struct {
	// Coordinates and the directives that don't belong there.
	rootFields           []rootField
	responseTypes        []textPair
	mutationTypes        []textPair
	resolvableKeys       []entityKeys
	nonExternalKeyFields []textPair
	nonKeyFields         []textPair
	nonEntities          []syntax.Sym
}
