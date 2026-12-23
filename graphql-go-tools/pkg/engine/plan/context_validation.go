package plan

import (
	"errors"
	"fmt"
	"strings"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
)

// contextArgumentKey identifies a field argument. It is used as a map key to
// detect arguments that are configured more than once.
type contextArgumentKey struct {
	// typeName is the type that owns the field.
	typeName     string
	fieldName    string
	argumentName string
}

// validateContextConfiguration checks that every context argument can be satisfied
// by the context providers of the same data source, and that the configuration
// stays within what the planner supports. The metadata must be initialised.
func validateContextConfiguration(metadata *FederationMetaData, schema *ast.Document) error {
	if len(metadata.ContextArguments) > 0 && len(metadata.ContextProviders) == 0 {
		return errors.New("context arguments are configured, but there are no context providers")
	}
	if schema == nil {
		return errors.New("context configuration requires an upstream schema")
	}

	// providerNodes holds the schema nodes of the types that set each context.
	providerNodes := make(map[string][]ast.Node, len(metadata.ContextProviders))
	for _, provider := range metadata.ContextProviders {
		node, err := validateContextProvider(provider, schema)
		if err != nil {
			return fmt.Errorf("context provider %q: %w", provider.ContextName, err)
		}
		providerNodes[provider.ContextName] = append(providerNodes[provider.ContextName], node)
	}

	seen := make(map[contextArgumentKey]struct{}, len(metadata.ContextArguments))
	for _, argument := range metadata.ContextArguments {
		key := contextArgumentKey{typeName: argument.TypeName, fieldName: argument.FieldName, argumentName: argument.ArgumentName}
		if _, exists := seen[key]; exists {
			return fmt.Errorf("context argument %s.%s(%s:): is configured more than once", argument.TypeName, argument.FieldName, argument.ArgumentName)
		}
		seen[key] = struct{}{}

		providers := providerNodes[argument.ContextName]
		if len(providers) == 0 {
			return fmt.Errorf("context argument %s.%s(%s:): context %q is not set by any type", argument.TypeName, argument.FieldName, argument.ArgumentName, argument.ContextName)
		}

		if err := validateContextArgument(argument, metadata, schema, providers); err != nil {
			return fmt.Errorf("context argument %s.%s(%s:): %w", argument.TypeName, argument.FieldName, argument.ArgumentName, err)
		}
	}

	return nil
}

// validateContextProvider checks the provider's type and returns its schema node.
func validateContextProvider(provider ContextProvider, schema *ast.Document) (ast.Node, error) {
	// Phase 1 limit: abstract providers.
	concrete, ok := provider.Provider.(ConcreteContextProvider)
	if !ok {
		return ast.InvalidNode, errors.New("abstract providers are not supported")
	}

	node, exists := schema.NodeByNameStr(concrete.TypeName)
	if !exists {
		return ast.InvalidNode, fmt.Errorf("type %q is not defined in the upstream schema", concrete.TypeName)
	}
	if node.Kind != ast.NodeKindObjectTypeDefinition {
		return ast.InvalidNode, fmt.Errorf("type %q is not an object type", concrete.TypeName)
	}
	return node, nil
}

// validateContextArgument checks one context argument against the types that set its context.
// providers must not be empty.
func validateContextArgument(argument ContextArgument, metadata *FederationMetaData, schema *ast.Document, providers []ast.Node) error {
	owner, exists := schema.NodeByNameStr(argument.TypeName)
	if !exists {
		return fmt.Errorf("type %q is not defined in the upstream schema", argument.TypeName)
	}

	fieldName := []byte(argument.FieldName)
	if _, exists := schema.NodeFieldDefinitionByName(owner, fieldName); !exists {
		return fmt.Errorf("field %q is not defined on type %q", argument.FieldName, argument.TypeName)
	}

	argumentRef := schema.NodeFieldDefinitionArgumentDefinitionByName(owner, fieldName, []byte(argument.ArgumentName))
	if argumentRef == ast.InvalidRef {
		return errors.New("argument is not defined in the upstream schema")
	}
	// The field is always resolved by its own entity fetch, which needs a key.
	if len(metadata.RequiredFieldsByKey(argument.TypeName)) == 0 {
		return fmt.Errorf("type %q has no resolvable key", argument.TypeName)
	}

	argumentType := schema.InputValueDefinitionType(argumentRef)
	if err := validateContextArgumentTypeLimits(argumentType, schema); err != nil {
		return err
	}

	selection, err := parseContextSelection(argument.ContextSelection)
	if err != nil {
		return err
	}
	for _, provider := range providers {
		if err := validateContextSelection(selection, provider, argumentType, schema); err != nil {
			return fmt.Errorf("selection %q on provider %q: %w", argument.ContextSelection, schema.NodeNameString(provider), err)
		}
	}
	return nil
}

// validateContextArgumentTypeLimits holds the Phase 1 limits on the argument type.
func validateContextArgumentTypeLimits(argumentType int, schema *ast.Document) error {
	if !schema.TypeIsScalar(argumentType, schema) && !schema.TypeIsEnum(argumentType, schema) {
		return errors.New("only scalar and enum arguments are supported")
	}
	return nil
}

// parseContextSelection parses a braced selection set.
func parseContextSelection(selection string) (*ast.Document, error) {
	if !strings.HasPrefix(strings.TrimSpace(selection), "{") {
		return nil, fmt.Errorf("selection %q must be a selection set in braces", selection)
	}
	doc, report := astparser.ParseGraphqlDocumentString(selection)
	if report.HasErrors() {
		return nil, fmt.Errorf("selection %q could not be parsed: %w", selection, &report)
	}
	if len(doc.RootNodes) != 1 {
		return nil, fmt.Errorf("selection %q must be a single selection set", selection)
	}
	return &doc, nil
}

// validateContextSelection follows the selection from the provider to its leaf
// and checks that the leaf value can be passed to the argument.
func validateContextSelection(selection *ast.Document, provider ast.Node, argumentType int, schema *ast.Document) error {
	parent := provider
	selectionSet := selection.OperationDefinitions[selection.RootNodes[0].Ref].SelectionSet
	nullable := false

	for {
		fieldRef, err := singleContextSelectionField(selection, selectionSet)
		if err != nil {
			return err
		}
		fieldName := selection.FieldNameBytes(fieldRef)
		definitionRef, exists := schema.NodeFieldDefinitionByName(parent, fieldName)
		if !exists {
			return fmt.Errorf("field %q is not defined on type %q", fieldName, schema.NodeNameString(parent))
		}

		// Selections can't pass arguments, so the field must work without them.
		for _, argumentRef := range schema.FieldDefinitionArgumentsDefinitions(definitionRef) {
			if !schema.InputValueDefinitionArgumentIsOptional(argumentRef) {
				return fmt.Errorf("field %q has required arguments, which is not supported", fieldName)
			}
		}

		fieldType := schema.FieldDefinitionType(definitionRef)
		// One nullable field on the path is enough for the selected value to be null,
		// even when the last field is non-null.
		if !schema.TypeIsNonNull(fieldType) {
			nullable = true
		}

		// Phase 1 limit: list values.
		if schema.TypeIsList(fieldType) {
			return fmt.Errorf("field %q returns a list, which is not supported", fieldName)
		}

		if !selection.FieldHasSelections(fieldRef) {
			return validateContextLeaf(fieldName, fieldType, nullable, argumentType, schema)
		}
		selectionSet = selection.Fields[fieldRef].SelectionSet
		parent, _ = schema.NodeByName(schema.ResolveTypeNameBytes(fieldType))
	}
}

// singleContextSelectionField returns the only field of a selection set.
//
// TODO(2026-12-16): this must change in a future phase to support fragment selections.
// A selection with several type conditions has more than one entry, but can still
// resolve to a single value per provider type.
func singleContextSelectionField(selection *ast.Document, selectionSet int) (int, error) {
	refs := selection.SelectionSets[selectionSet].SelectionRefs
	if len(refs) != 1 {
		return ast.InvalidRef, errors.New("must select exactly one value")
	}
	// Phase 1 limit: type conditions.
	if selection.Selections[refs[0]].Kind != ast.SelectionKindField {
		return ast.InvalidRef, errors.New("type conditions and fragments are not supported")
	}

	fieldRef := selection.Selections[refs[0]].Ref
	if selection.FieldAliasIsDefined(fieldRef) || selection.FieldHasArguments(fieldRef) || selection.FieldHasDirectives(fieldRef) {
		return ast.InvalidRef, fmt.Errorf("field %q must not have an alias, arguments or directives", selection.FieldNameString(fieldRef))
	}
	return fieldRef, nil
}

// validateContextLeaf checks that the selected field's type fits the argument type.
// nullable is true when the field or any field on the way to it can be null.
func validateContextLeaf(fieldName ast.ByteSlice, leafType int, nullable bool, argumentType int, schema *ast.Document) error {
	// Phase 1 limit: composite values.
	if !schema.TypeIsScalar(leafType, schema) && !schema.TypeIsEnum(leafType, schema) {
		return fmt.Errorf("field %q must be a scalar or enum", fieldName)
	}
	leafName, argumentName := schema.ResolveTypeNameString(leafType), schema.ResolveTypeNameString(argumentType)
	if leafName != argumentName {
		return fmt.Errorf("field %q of type %q does not match the argument type %q", fieldName, leafName, argumentName)
	}
	if nullable && schema.TypeIsNonNull(argumentType) {
		return errors.New("value can be null, but the argument is non-null")
	}
	return nil
}
