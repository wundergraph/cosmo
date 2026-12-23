// `@openfed__subscriptionFilter`: conditions on the events of a subscription field.

package supergraph

import (
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/wundergraph/cosmo/composition-go/merge"
	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

const maxDepth uint32 = 5

type FilterValueKind uint8

const (
	FilterValueNull FilterValueKind = iota
	FilterValueBoolean
	FilterValueNumber
	FilterValueText
)

type FilterValue struct {
	Kind    FilterValueKind
	Boolean bool
	Number  float64
	Text    syntax.Sym
}

type FilterConditionKind uint8

const (
	FilterConditionAnd FilterConditionKind = iota
	FilterConditionIn
	FilterConditionNot
	FilterConditionOr
)

type FilterCondition struct {
	Kind FilterConditionKind
	// The conditions of `And` and `Or`.
	Conditions []FilterCondition
	// The field path and values of `In`.
	FieldPath []syntax.Sym
	Values    []FilterValue
	// The condition of `Not`.
	Condition *FilterCondition
}

// `type Checked<T> = Result<T, Vec<String>>` becomes a return of `(T, []string, bool)`.

func filterValue(names *syntax.Interner, value syntax.Value) FilterValue {
	switch value.Kind {
	case syntax.ValueBoolean:
		return FilterValue{Kind: FilterValueBoolean, Boolean: value.Bool}
	case syntax.ValueInt, syntax.ValueFloat:
		// The lexer only lets GraphQL numbers through: `-?(0|[1-9][0-9]*)`, optionally followed by
		// `\.[0-9]+` and `[eE][+-]?[0-9]+`. Rust's `str::parse::<f64>` and Go's `strconv.ParseFloat` both
		// accept all of these and round them correctly, so they give the same number. They differ on
		// overflow only: Rust returns infinity, while Go returns infinity together with `ErrRange`, which
		// is why that error keeps the number. Underflow gives zero, or the nearest subnormal, in both.
		number, err := strconv.ParseFloat(names.Text(value.Sym), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			number = math.NaN()
		}
		return FilterValue{Kind: FilterValueNumber, Number: number}
	case syntax.ValueString, syntax.ValueBlock, syntax.ValueEnum:
		return FilterValue{Kind: FilterValueText, Text: value.Sym}
	default:
		return FilterValue{Kind: FilterValueNull}
	}
}

func valueKindName(value syntax.Value) string {
	switch value.Kind {
	case syntax.ValueBoolean:
		return "Boolean"
	case syntax.ValueInt:
		return "Int"
	case syntax.ValueFloat:
		return "Float"
	case syntax.ValueString, syntax.ValueBlock:
		return "String"
	case syntax.ValueEnum:
		return "Enum"
	case syntax.ValueObject:
		return "Object"
	case syntax.ValueList:
		return "ListValue"
	case syntax.ValueVariable:
		return "Variable"
	default:
		// `Value::Null | Value::Absent`.
		return "Null"
	}
}

// Checks one filter against one object that the field can return.
type check struct {
	builder      *builder
	object       int
	subgraph     syntax.Sym
	exceedsDepth bool
}

func (b *builder) ReadFilters() {
	graph := b.graph
	for index, coordinates := range graph.Filters.Keys() {
		filter := graph.Filters.ValueAt(index)
		field := &graph.Fields[filter.Field]
		if graph.Inaccessible.Contains(coordinates) || b.isFieldHidden(filter.Field) {
			continue
		}
		condition, found, ok := b.readFilter(filter, field.OfType.Name)
		switch {
		case ok && condition != nil:
			b.configuration(field.Parent, field.Name).Filter = condition
		case ok:
		default:
			coordinates := b.text(coordinates)
			b.errors = append(b.errors, messages.InvalidSubscriptionFilterDirectiveError(coordinates, found))
		}
	}
}

// `None` if there is nothing to configure, or something that is reported elsewhere.
func (b *builder) readFilter(filter *merge.Filter, namedType syntax.Sym) (*FilterCondition, []string, bool) {
	name := b.text(namedType)
	position, ok := b.source.Types.Get(namedType)
	if !ok {
		return nil, []string{messages.SubscriptionFilterNamedTypeError(name)}, false
	}
	if b.isTypeHidden(position) {
		return nil, nil, true
	}
	kind := b.graph.Types[position].Kind
	if kind == syntax.KindObject {
		checked, found, ok := b.checkFilter(filter, position)
		if !ok && len(found) == 0 {
			return nil, nil, true
		}
		if !ok {
			return nil, found, false
		}
		return &checked, nil, true
	}
	if kind != syntax.KindInterface && kind != syntax.KindUnion {
		error := messages.SubscriptionFilterUnsupportedNamedTypeKindError(name, subgraph.KindNodeName(kind))
		return nil, []string{error}, false
	}
	var objects []int
	if concreteTypes, ok := b.graph.ConcreteTypes.Get(namedType); ok {
		for _, concreteType := range concreteTypes.AsSlice() {
			if position, ok := b.source.Types.Get(concreteType); ok {
				if b.graph.Types[position].Kind == syntax.KindObject && !b.isTypeHidden(position) {
					objects = append(objects, position)
				}
			}
		}
	}
	if len(objects) == 0 {
		return nil, []string{messages.SubscriptionFilterNoAccessibleConcreteTypesError(name, subgraph.KindName(kind))}, false
	}
	var condition *FilterCondition
	var found []string
	for _, object := range objects {
		checked, invalid, ok := b.checkFilter(filter, object)
		switch {
		case ok:
			if condition == nil {
				condition = &checked
			}
		case len(invalid) == 0:
		default:
			object, detail := b.text(b.graph.Types[object].Name), strings.Join(invalid, "\n")
			if kind == syntax.KindUnion {
				found = append(found, messages.SubscriptionFilterUnionMemberInvalidError(name, object, detail))
			} else {
				found = append(found, messages.SubscriptionFilterInterfaceImplementationInvalidError(name, object, detail))
			}
		}
	}
	if condition == nil || len(found) != 0 {
		return nil, found, false
	}
	return condition, nil, true
}

// Without a message, the directive itself is invalid, which is reported elsewhere.
func (b *builder) checkFilter(filter *merge.Filter, object int) (FilterCondition, []string, bool) {
	arguments := b.source.Ast.ArgumentsOf(filter.Directive.Arguments)
	if len(arguments) != 1 {
		return FilterCondition{}, nil, false
	}
	argument := arguments[0]
	if argument.Value.Kind != syntax.ValueObject {
		return FilterCondition{}, []string{messages.SubscriptionFilterConditionInvalidInputFieldTypeError(
			"condition",
			"Object",
			valueKindName(argument.Value),
		)}, false
	}
	fields := argument.Value.Span
	check := check{builder: b, object: object, subgraph: filter.Subgraph, exceedsDepth: false}
	return check.condition(fields, 0, "condition")
}

func (c *check) checkDepth(depth uint32, path string) ([]string, bool) {
	if depth > maxDepth || c.exceedsDepth {
		c.exceedsDepth = true
		return []string{messages.SubscriptionFilterConditionDepthExceededError(path)}, false
	}
	return nil, true
}

func (c *check) condition(fields syntax.Span, depth uint32, path string) (FilterCondition, []string, bool) {
	if found, ok := c.checkDepth(depth, path); !ok {
		return FilterCondition{}, found, false
	}
	arguments := c.builder.source.Ast.ArgumentsOf(fields)
	if len(arguments) != 1 {
		error :=
			messages.SubscriptionFilterConditionInvalidInputFieldNumberError(path, int64(fields.Len()))
		return FilterCondition{}, []string{error}, false
	}
	name, value := arguments[0].Name, arguments[0].Value
	text := c.builder.text(name)
	isList := name == syntax.AndUpper || name == syntax.OrUpper
	if !isList && name != syntax.InUpper && name != syntax.NotUpper {
		return FilterCondition{}, []string{messages.SubscriptionFilterConditionInvalidInputFieldError(path, text)}, false
	}
	path = path + "." + text
	switch {
	case value.Kind == syntax.ValueObject && name == syntax.InUpper:
		return c.fieldCondition(value.Span, depth+1, path)
	case value.Kind == syntax.ValueObject && name == syntax.NotUpper:
		condition, found, ok := c.condition(value.Span, depth+1, path)
		if !ok {
			return FilterCondition{}, found, false
		}
		return FilterCondition{Kind: FilterConditionNot, Condition: &condition}, nil, true
	case value.Kind == syntax.ValueList && isList:
		conditions, found, ok := c.conditions(value.Span, depth+1, path)
		if !ok {
			return FilterCondition{}, found, false
		}
		if name == syntax.AndUpper {
			return FilterCondition{Kind: FilterConditionAnd, Conditions: conditions}, nil, true
		}
		return FilterCondition{Kind: FilterConditionOr, Conditions: conditions}, nil, true
	default:
		expected := "Object"
		if isList {
			expected = "list"
		}
		var actual string
		switch value.Kind {
		case syntax.ValueList:
			actual = "list"
		default:
			actual = valueKindName(value)
		}
		return FilterCondition{}, []string{messages.SubscriptionFilterConditionInvalidInputFieldTypeError(
			path,
			expected,
			actual,
		)}, false
	}
}

func (c *check) conditions(items syntax.Span, depth uint32, path string) ([]FilterCondition, []string, bool) {
	if items.IsEmpty() || items.Len() > 5 {
		return nil, []string{messages.SubscriptionFilterArrayConditionInvalidLengthError(
			path,
			int64(items.Len()),
		)}, false
	}
	var conditions []FilterCondition
	var found []string
	var invalid []string
	for index, item := range c.builder.source.Ast.ItemsOf(items) {
		if item.Kind != syntax.ValueObject {
			invalid = append(invalid, strconv.Itoa(index))
			continue
		}
		fields := item.Span
		// The first invalid item is enough.
		if len(found) != 0 {
			continue
		}
		condition, errors, ok := c.condition(fields, depth, path+"["+strconv.Itoa(index)+"]")
		if ok {
			conditions = append(conditions, condition)
		} else {
			found = errors
		}
	}
	if len(invalid) != 0 {
		found = append(found, messages.SubscriptionFilterArrayConditionInvalidItemTypeErrorMessage(path, invalid))
	}
	if len(found) == 0 {
		return conditions, nil, true
	}
	return nil, found, false
}

func (c *check) fieldCondition(fields syntax.Span, depth uint32, path string) (FilterCondition, []string, bool) {
	if found, ok := c.checkDepth(depth, path); !ok {
		return FilterCondition{}, found, false
	}
	var fieldPath []syntax.Sym
	var values []FilterValue
	defined, duplicated, invalid := subgraph.NewSymSet(), subgraph.NewSymSet(), subgraph.NewSymSet()
	var messageList []string
	for _, argument := range c.builder.source.Ast.ArgumentsOf(fields) {
		name, value := argument.Name, argument.Value
		inputPath := path + "." + c.builder.text(name)
		if name != syntax.FieldPath && name != syntax.Values {
			invalid.Insert(name)
		} else if !defined.Insert(name) {
			duplicated.Insert(name)
		} else if name == syntax.FieldPath {
			if path, message, ok := c.fieldPath(value, inputPath); ok {
				fieldPath = path
			} else {
				messageList = append(messageList, message)
			}
		} else {
			if checked, message, ok := c.values(value, inputPath); ok {
				values = checked
			} else {
				messageList = append(messageList, message)
			}
		}
	}
	if duplicated.IsEmpty() && invalid.IsEmpty() && len(messageList) == 0 {
		return FilterCondition{Kind: FilterConditionIn, FieldPath: fieldPath, Values: values}, nil, true
	}
	texts := func(names []syntax.Sym) []string { return subgraph.Texts(c.builder.names, names) }
	missing := []syntax.Sym{syntax.FieldPath, syntax.Values}
	missing = slices.DeleteFunc(missing, func(name syntax.Sym) bool { return defined.Contains(name) })
	return FilterCondition{}, []string{messages.SubscriptionFieldConditionInvalidInputFieldError(
		path,
		texts(missing),
		texts(duplicated.AsSlice()),
		texts(invalid.AsSlice()),
		messageList,
	)}, false
}

func (c *check) values(value syntax.Value, path string) ([]FilterValue, string, bool) {
	var items []syntax.Value
	switch value.Kind {
	case syntax.ValueNull, syntax.ValueObject:
		return nil, messages.InvalidInputFieldTypeErrorMessage(path, "list", valueKindName(value)), false
	case syntax.ValueList:
		items = c.builder.source.Ast.ItemsOf(value.Span)
	default:
		return []FilterValue{filterValue(c.builder.names, value)}, "", true
	}
	var values []FilterValue
	var invalid []string
	for index, item := range items {
		if item.Kind == syntax.ValueObject || item.Kind == syntax.ValueList {
			invalid = append(invalid, strconv.Itoa(index))
			continue
		}
		value := filterValue(c.builder.names, item)
		// `==` on the struct is the derived `PartialEq`: a NaN number equals nothing, also in Rust.
		if !slices.Contains(values, value) {
			values = append(values, value)
		}
	}
	if len(invalid) != 0 {
		return nil, messages.SubscriptionFieldConditionInvalidValuesArrayErrorMessage(path, invalid), false
	}
	if len(values) == 0 {
		return nil, messages.SubscriptionFieldConditionEmptyValuesArrayErrorMessage(path), false
	}
	return values, "", true
}

// Follows a path of fields to a leaf.
func (c *check) fieldPath(value syntax.Value, inputPath string) ([]syntax.Sym, string, bool) {
	if value.Kind != syntax.ValueString && value.Kind != syntax.ValueBlock {
		kind := valueKindName(value)
		return nil, messages.InvalidInputFieldTypeErrorMessage(inputPath, "string", kind), false
	}
	text := value.Sym
	builder := c.builder
	graph, names := builder.graph, builder.names
	path := names.Text(text)
	var fields []syntax.Sym
	parent, hasParent := c.object, true
	namedType := graph.Types[c.object].Name
	length := 0
	for _, name := range strings.Split(path, ".") {
		length += len(name)
		if len(fields) != 0 {
			length += 1
		}
		partial := path[:length]
		if !hasParent || graph.Types[parent].Kind != syntax.KindObject {
			return nil, messages.InvalidSubscriptionFieldConditionFieldPathParentErrorMessage(
				inputPath, path, partial,
			), false
		}
		position := parent
		parentName := names.Text(graph.Types[position].Name)
		var field *merge.MergedField
		if symbol, ok := names.Find(name); ok {
			if child, ok := graph.FindChild(position, symbol); ok {
				field = &graph.Fields[child]
			}
		}
		if field == nil {
			return nil, messages.UndefinedSubscriptionFieldConditionFieldPathFieldErrorMessage(
				inputPath, path, partial, name, parentName,
			), false
		}
		isDefined := false
		for instance := range graph.InstancesOf(field.Instances) {
			if builder.source.Subgraphs[instance.Subgraph].Name == c.subgraph {
				isDefined = true
				break
			}
		}
		if !isDefined {
			return nil, messages.InvalidSubscriptionFieldConditionFieldPathFieldErrorMessage(
				inputPath,
				path,
				partial,
				parentName+"."+name,
				names.Text(c.subgraph),
			), false
		}
		fields = append(fields, field.Name)
		namedType = field.OfType.Name
		if subgraph.IsBaseScalar(namedType) {
			parent, hasParent = 0, false
		} else {
			parent, hasParent = builder.source.Types.Get(namedType)
		}
	}
	if !hasParent {
		return fields, "", true
	}
	switch kind := graph.Types[parent].Kind; kind {
	case syntax.KindScalar, syntax.KindEnum:
		return fields, "", true
	default:
		last := path[strings.LastIndexByte(path, '.')+1:]
		return nil, messages.NonLeafSubscriptionFieldConditionFieldPathFinalFieldErrorMessage(
			inputPath,
			path,
			last,
			subgraph.KindName(kind),
			names.Text(namedType),
		), false
	}
}
