package connectrpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"connectrpc.com/connect"
	"go.uber.org/zap"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"

	"github.com/wundergraph/cosmo/router/internal/headers"
)

var (
	ErrInternalServer = errors.New("internal server error")
)

// requestHeadersKey is a custom context key for storing request headers
type requestHeadersKey struct{}

// withRequestHeaders adds request headers to the context
func withRequestHeaders(ctx context.Context, headers http.Header) context.Context {
	return context.WithValue(ctx, requestHeadersKey{}, headers)
}

// headersFromContext extracts the request headers from the context
func headersFromContext(ctx context.Context) (http.Header, error) {
	value := ctx.Value(requestHeadersKey{})
	if value == nil {
		return nil, fmt.Errorf("missing request headers")
	}
	headers, ok := value.(http.Header)
	if !ok {
		return nil, fmt.Errorf("invalid request headers type")
	}
	return headers, nil
}

// Metadata keys for Connect error metadata
const (
	MetaKeyHTTPStatus          = "http-status"
	MetaKeyErrorClassification = "error-classification"
	MetaKeyGraphQLErrors       = "graphql-errors"
	MetaKeyGraphQLPartialData  = "graphql-partial-data"
	MetaKeyHTTPResponseBody    = "http-response-body"
)

// Error classification values
const (
	ErrorClassificationCritical = "CRITICAL"
	ErrorClassificationPartial  = "PARTIAL"
)

// GraphQLRequest represents a GraphQL request structure
type GraphQLRequest struct {
	Query     string          `json:"query"`
	Variables json.RawMessage `json:"variables,omitempty"`
}

// GraphQLErrorLocation represents the location of an error in the GraphQL query
type GraphQLErrorLocation struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

// GraphQLError represents an error returned in a GraphQL response
type GraphQLError struct {
	Message    string                 `json:"message"`
	Path       []any                  `json:"path,omitempty"`
	Locations  []GraphQLErrorLocation `json:"locations,omitempty"`
	Extensions map[string]any         `json:"extensions,omitempty"`
}

// GraphQLResponse represents a GraphQL response structure
type GraphQLResponse struct {
	Errors     []GraphQLError            `json:"errors,omitempty"`
	Data       json.RawMessage           `json:"data,omitempty"`
	Extensions GraphQLResponseExtensions `json:"extensions"`
}

type GraphQLResponseExtensions struct {
	Authorization struct {
		MissingScopes []json.RawMessage `json:"missingScopes"`
	} `json:"authorization"`
}

// RPCHandler handles RPC requests and orchestrates GraphQL execution
type RPCHandler struct {
	graphqlEndpoint           string
	httpClient                *http.Client
	logger                    *zap.Logger
	operationRegistry         *OperationRegistry
	protoLoader               *ProtoLoader
	enableConditionalPlanning bool
	opBoolVarCache            sync.Map // key: "service\x00method" -> *operationDirectiveBoolVars
}

// HandlerConfig contains configuration for the RPC handler
type HandlerConfig struct {
	GraphQLEndpoint           string
	HTTPClient                *http.Client
	Logger                    *zap.Logger
	OperationRegistry         *OperationRegistry
	ProtoLoader               *ProtoLoader
	EnableConditionalPlanning bool
}

// NewRPCHandler creates a new RPC handler
func NewRPCHandler(config HandlerConfig) (*RPCHandler, error) {
	if config.GraphQLEndpoint == "" {
		return nil, fmt.Errorf("graphql endpoint cannot be empty")
	}

	if config.HTTPClient == nil {
		return nil, fmt.Errorf("http client cannot be nil")
	}

	if config.Logger == nil {
		return nil, fmt.Errorf("logger is required")
	}

	if config.OperationRegistry == nil {
		return nil, fmt.Errorf("operation registry is required")
	}

	if config.ProtoLoader == nil {
		return nil, fmt.Errorf("proto loader is required")
	}

	// Ensure the endpoint has a protocol
	if !strings.Contains(config.GraphQLEndpoint, "://") {
		config.GraphQLEndpoint = "http://" + config.GraphQLEndpoint
	}

	return &RPCHandler{
		graphqlEndpoint:           config.GraphQLEndpoint,
		httpClient:                config.HTTPClient,
		logger:                    config.Logger,
		operationRegistry:         config.OperationRegistry,
		protoLoader:               config.ProtoLoader,
		enableConditionalPlanning: config.EnableConditionalPlanning,
	}, nil
}

// HandleRPC processes an RPC request and returns a response
// serviceName: fully qualified service name (e.g., "mypackage.MyService")
// methodName: the RPC method name (e.g., "GetUser" or "QueryGetUser")
// requestJSON: the JSON-encoded request body
// ctx: request context with headers
func (h *RPCHandler) HandleRPC(ctx context.Context, serviceName, methodName string, requestJSON []byte) ([]byte, error) {
	h.logger.Debug("handling RPC request",
		zap.String("service", serviceName),
		zap.String("method", methodName),
		zap.String("request_json", string(requestJSON)))

	// Look up operation from registry scoped to this service
	// This ensures operations can only be called from their owning service
	// The method name must exactly match the operation name
	operation := h.operationRegistry.GetOperationForService(serviceName, methodName)
	if operation == nil {
		// Log all available operations for this service to help diagnose the issue
		allOps := h.operationRegistry.GetAllOperationsForService(serviceName)
		var availableOps []string
		for _, op := range allOps {
			availableOps = append(availableOps, op.Name)
		}
		h.logger.Error("operation not found",
			zap.String("service", serviceName),
			zap.String("requested_method", methodName),
			zap.Strings("available_operations", availableOps))
		return nil, fmt.Errorf("operation not found for service %s: %s", serviceName, methodName)
	}

	h.logger.Debug("resolved operation",
		zap.String("service", serviceName),
		zap.String("rpc_method", methodName),
		zap.String("operation", operation.Name),
		zap.String("type", operation.OperationType))

	// Convert proto JSON to GraphQL variables using this single immutable
	// operation snapshot so concurrent registry reloads cannot mix metadata.
	variables, err := h.convertProtoJSONToGraphQLVariablesWithOp(serviceName, methodName, operation.OperationString, requestJSON)
	if err != nil {
		return nil, fmt.Errorf("failed to convert proto JSON to GraphQL variables: %w", err)
	}

	// Execute the GraphQL query
	responseJSON, err := h.executeGraphQL(ctx, operation.OperationString, variables)
	if err != nil {
		return nil, fmt.Errorf("failed to execute GraphQL query: %w", err)
	}

	// Convert the GraphQL response back to proto JSON. This is the inverse of the request-path
	// transform: the subgraph emits bare GraphQL enum values (e.g. "HAPPY"), but the Vanguard
	// transcoder parses this JSON against the method's output descriptor, which only knows the
	// proto-prefixed value names (e.g. "MOOD_HAPPY"). Without re-adding the prefix the enum is
	// dropped on the binary/gRPC wire and falls back to *_UNSPECIFIED on the JSON wire.
	protoResponseJSON, err := h.convertGraphQLResponseToProtoJSON(serviceName, methodName, responseJSON)
	if err != nil {
		return nil, fmt.Errorf("failed to convert GraphQL response to proto JSON: %w", err)
	}

	return protoResponseJSON, nil
}

// convertProtoJSONToGraphQLVariables processes proto JSON for GraphQL compatibility.
//
// IMPORTANT: Field names ARE converted here when graphql_variable_name field options are present.
// Protobuf JSON marshaling automatically converts field names from snake_case (in .proto files)
// to camelCase (in JSON) per the protobuf JSON specification. By the time this function receives
// the data, field names are already in camelCase format.
//
// This function performs two types of transformations:
//  1. Field name mapping: Uses graphql_variable_name field options to rename fields
//     Example: "hasPets" (proto JSON) → "HAS_PETS" (GraphQL variable)
//  2. Enum value transformations:
//     - Strips proto enum type prefixes: MOOD_HAPPY → HAPPY, STATUS_ACTIVE → ACTIVE
//     - Omits _UNSPECIFIED enum values (proto default values that don't exist in GraphQL)
//
// DESIGN RATIONALE:
// - Proto field options allow explicit mapping between proto JSON and GraphQL variable names
// - Proto enums include type prefix for namespacing (MOOD_HAPPY, STATUS_ACTIVE)
// - GraphQL enums omit the prefix for cleaner API (HAPPY, ACTIVE)
// - _UNSPECIFIED is proto's zero value (doesn't exist in GraphQL schemas)
//
// This matches the behavior of tools like protographic which generate GraphQL schemas
// from proto definitions.
func (h *RPCHandler) convertProtoJSONToGraphQLVariables(serviceName, methodName string, protoJSON []byte) (json.RawMessage, error) {
	var opString string
	if h.operationRegistry != nil {
		if op := h.operationRegistry.GetOperationForService(serviceName, methodName); op != nil {
			opString = op.OperationString
		}
	}
	return h.convertProtoJSONToGraphQLVariablesWithOp(serviceName, methodName, opString, protoJSON)
}

func (h *RPCHandler) convertProtoJSONToGraphQLVariablesWithOp(serviceName, methodName, opString string, protoJSON []byte) (json.RawMessage, error) {
	if len(protoJSON) == 0 && !h.enableConditionalPlanning {
		return json.RawMessage("{}"), nil
	}

	var protoData map[string]any
	if len(protoJSON) == 0 {
		protoData = make(map[string]any)
	} else {
		if err := json.Unmarshal(protoJSON, &protoData); err != nil {
			return nil, fmt.Errorf("failed to unmarshal proto JSON: %w", err)
		}
		if protoData == nil {
			protoData = make(map[string]any)
		}
	}

	// Get proto message descriptor for enum detection and field options
	// If protoLoader is not available, we can't do transformations, so return as-is
	if h.protoLoader == nil {
		if len(protoJSON) == 0 {
			return json.RawMessage("{}"), nil
		}
		return protoJSON, nil
	}

	method, err := h.protoLoader.GetMethod(serviceName, methodName)
	if err != nil {
		// Method not found in proto loader - this shouldn't happen in production
		// since operations are registered from proto definitions, but in tests
		// or edge cases we may not have the full schema loaded
		h.logger.Debug("method not found in proto loader, skipping transformations",
			zap.String("service", serviceName),
			zap.String("method", methodName),
			zap.Error(err))
		if len(protoJSON) == 0 {
			return json.RawMessage("{}"), nil
		}
		return protoJSON, nil
	}

	messageDesc := method.InputMessageDescriptor
	if messageDesc == nil {
		// This shouldn't happen with valid proto definitions
		h.logger.Warn("input message descriptor is nil, skipping transformations",
			zap.String("service", serviceName),
			zap.String("method", methodName))
		if len(protoJSON) == 0 {
			return json.RawMessage("{}"), nil
		}
		return protoJSON, nil
	}

	// Check if any transformations are actually needed (single metadata lookup per RPC).
	var boolVarInfo *operationDirectiveBoolVars
	needsBoolMaterialization := false
	if h.enableConditionalPlanning {
		boolVarInfo = h.getOperationDirectiveBoolVarsForOp(serviceName, methodName, opString)
		needsBoolMaterialization = needsDirectiveBoolMaterialization(boolVarInfo, protoData, messageDesc)
	}
	needsTransformation := h.needsTransformation(protoData, messageDesc)
	if !needsTransformation && !needsBoolMaterialization {
		// Input already matches expected format, return as-is
		if len(protoJSON) == 0 {
			return json.RawMessage("{}"), nil
		}
		return protoJSON, nil
	}

	// Create a set to track fields that came from _UNSPECIFIED enums
	unspecifiedFields := make(map[string]bool)

	graphqlData := h.convertKeysRecursiveWithTracking(protoData, messageDesc, "", unspecifiedFields)

	if needsBoolMaterialization {
		if m, ok := graphqlData.(map[string]any); ok {
			h.materializeImplicitProto3DirectiveBoolsFromInfo(serviceName, methodName, boolVarInfo, m, messageDesc)
		}
	}

	graphqlJSON, err := json.Marshal(graphqlData)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal GraphQL variables: %w", err)
	}

	return graphqlJSON, nil
}

// operationDirectiveBoolVars caches which variables of a ConnectRPC GraphQL
// operation are used as boolean guards in @skip/@include/@defer directives and
// whether any of those variables are dual-used with a conflicting default.
type operationDirectiveBoolVars struct {
	operationString    string
	directiveVars      map[string]bool
	nonDirectiveVars   map[string]bool
	hasNonFalseDefault map[string]bool
}

func (h *RPCHandler) getOperationDirectiveBoolVarsForOp(serviceName, methodName, currentOpString string) *operationDirectiveBoolVars {
	key := serviceName + "\x00" + methodName
	if cached, ok := h.opBoolVarCache.Load(key); ok {
		if entry := cached.(*operationDirectiveBoolVars); entry.operationString == currentOpString {
			return entry
		}
	}

	info := &operationDirectiveBoolVars{
		operationString:    currentOpString,
		directiveVars:      make(map[string]bool),
		nonDirectiveVars:   make(map[string]bool),
		hasNonFalseDefault: make(map[string]bool),
	}

	if currentOpString != "" {
		doc, report := astparser.ParseGraphqlDocumentString(currentOpString)
		if !report.HasErrors() {
			// Record variable defaults.
			for i := range doc.VariableDefinitions {
				vd := doc.VariableDefinitions[i]
				if !vd.DefaultValue.IsDefined {
					continue
				}
				varName := doc.VariableValueNameString(vd.VariableValue.Ref)
				val := vd.DefaultValue.Value
				if val.Kind == ast.ValueKindBoolean && !doc.BooleanValue(val.Ref) {
					continue
				}
				info.hasNonFalseDefault[varName] = true
			}
			// Record directive boolean variables (@skip/@include/@defer).
			for i := range doc.Directives {
				dName := string(doc.DirectiveNameBytes(i))
				if dName != "skip" && dName != "include" && dName != "defer" {
					continue
				}
				if argVal, ok := doc.DirectiveArgumentValueByName(i, []byte("if")); ok && argVal.Kind == ast.ValueKindVariable {
					info.directiveVars[doc.VariableValueNameString(argVal.Ref)] = true
				}
			}
			// Record variables used in non-directive field arguments.
			var collectArgVars func(val ast.Value)
			collectArgVars = func(val ast.Value) {
				switch val.Kind {
				case ast.ValueKindVariable:
					info.nonDirectiveVars[doc.VariableValueNameString(val.Ref)] = true
				case ast.ValueKindList:
					for _, itemRef := range doc.ListValues[val.Ref].Refs {
						collectArgVars(doc.Values[itemRef])
					}
				case ast.ValueKindObject:
					for _, fieldRef := range doc.ObjectValues[val.Ref].Refs {
						collectArgVars(doc.ObjectFields[fieldRef].Value)
					}
				}
			}
			for i := range doc.Fields {
				f := doc.Fields[i]
				if !f.HasArguments {
					continue
				}
				for _, argRef := range f.Arguments.Refs {
					collectArgVars(doc.ArgumentValue(argRef))
				}
			}
		}
	}

	h.opBoolVarCache.Store(key, info)
	return info
}

func isImplicitPresenceProto3Bool(fd protoreflect.FieldDescriptor) bool {
	return fd.Kind() == protoreflect.BoolKind && !fd.HasPresence() && fd.ContainingOneof() == nil && !fd.IsList()
}

func graphqlVarNameForField(fd protoreflect.FieldDescriptor) string {
	if mapped := getGraphQLVariableName(fd); mapped != "" {
		return mapped
	}
	return fd.JSONName()
}

// needsDirectiveBoolMaterialization reports whether a directive variable is missing
// or was sent with its proto field name.
func needsDirectiveBoolMaterialization(info *operationDirectiveBoolVars, protoData map[string]any, messageDesc protoreflect.MessageDescriptor) bool {
	if info == nil || len(info.directiveVars) == 0 {
		return false
	}
	fields := messageDesc.Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if !isImplicitPresenceProto3Bool(fd) {
			continue
		}
		gqlName := graphqlVarNameForField(fd)
		if !info.directiveVars[gqlName] {
			continue
		}
		if _, presentByJSON := protoData[fd.JSONName()]; !presentByJSON {
			return true
		}
	}
	return false
}

func (h *RPCHandler) materializeImplicitProto3DirectiveBoolsFromInfo(serviceName, methodName string, info *operationDirectiveBoolVars, graphqlData map[string]any, messageDesc protoreflect.MessageDescriptor) {
	if info == nil || len(info.directiveVars) == 0 {
		return
	}
	fields := messageDesc.Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if !isImplicitPresenceProto3Bool(fd) {
			continue
		}
		gqlName := graphqlVarNameForField(fd)
		if !info.directiveVars[gqlName] {
			continue
		}
		if _, alreadyPresent := graphqlData[gqlName]; alreadyPresent {
			continue
		}
		// Proto JSON also accepts the proto field name as key.
		protoName := string(fd.Name())
		if value, presentByProto := graphqlData[protoName]; presentByProto {
			graphqlData[gqlName] = value
			delete(graphqlData, protoName)
			continue
		}
		if info.nonDirectiveVars[gqlName] && info.hasNonFalseDefault[gqlName] {
			// Still materialize proto3 implicit-presence false consistently so
			// proto3 false is never silently inverted to a GraphQL true default.
			h.logger.Warn("connectrpc_dual_use_bool_var_materialized_false",
				zap.String("service", serviceName),
				zap.String("method", methodName),
				zap.String("variable", gqlName))
		}
		graphqlData[gqlName] = false
	}
}

// convertKeysRecursiveWithTracking processes data recursively to:
// 1. Rename fields based on graphql_variable_name field options
// 2. Strip proto enum prefixes using schema information
// Tracks fields that came from _UNSPECIFIED enums and omits only those when empty.
func (h *RPCHandler) convertKeysRecursiveWithTracking(data any, messageDesc protoreflect.MessageDescriptor, pathPrefix string, unspecifiedFields map[string]bool) any {
	switch v := data.(type) {
	case map[string]any:
		result := make(map[string]any)
		for key, value := range v {
			fieldPath := pathPrefix + key

			var fieldDesc protoreflect.FieldDescriptor
			if messageDesc != nil {
				// Try to find field descriptor - protobuf JSON uses camelCase, but descriptors use original names
				fieldDesc = getFieldByJSONName(messageDesc, key)
			}

			convertedValue := h.convertValueRecursiveWithTracking(value, fieldDesc, fieldPath, unspecifiedFields)

			// Only omit empty strings that came from _UNSPECIFIED enum conversions
			if strVal, ok := convertedValue.(string); ok && strVal == "" {
				if unspecifiedFields[fieldPath] {
					// This empty string came from an _UNSPECIFIED enum, omit it
					continue
				}
				// Otherwise, it's a legitimate empty string, keep it
			}

			// Check if field has graphql_variable_name option
			outputKey := key
			if fieldDesc != nil {
				if graphqlVarName := getGraphQLVariableName(fieldDesc); graphqlVarName != "" {
					outputKey = graphqlVarName
				}
			}

			result[outputKey] = convertedValue
		}
		return result
	case []any:
		result := make([]any, len(v))
		for i, item := range v {
			itemPath := fmt.Sprintf("%s[%d].", pathPrefix, i)
			result[i] = h.convertKeysRecursiveWithTracking(item, messageDesc, itemPath, unspecifiedFields)
		}
		return result
	default:
		return h.convertValueRecursiveWithTracking(v, nil, pathPrefix, unspecifiedFields)
	}
}

// convertValueRecursiveWithTracking processes a value using field descriptor for schema-aware enum detection
// and marks fields that came from _UNSPECIFIED enums
func (h *RPCHandler) convertValueRecursiveWithTracking(value any, fieldDesc protoreflect.FieldDescriptor, fieldPath string, unspecifiedFields map[string]bool) any {
	switch v := value.(type) {
	case map[string]any:
		var nestedDesc protoreflect.MessageDescriptor
		if fieldDesc != nil {
			nestedDesc = getMessageType(fieldDesc)
		}
		return h.convertKeysRecursiveWithTracking(v, nestedDesc, fieldPath+".", unspecifiedFields)

	case []any:
		result := make([]any, len(v))
		for i, item := range v {
			itemPath := fmt.Sprintf("%s[%d]", fieldPath, i)
			result[i] = h.convertValueRecursiveWithTracking(item, fieldDesc, itemPath, unspecifiedFields)
		}
		return result

	case string:
		// Schema-aware: check if field is an enum type
		if fieldDesc != nil {
			enumDesc := getEnumType(fieldDesc)
			if enumDesc != nil {
				enumTypeName := string(enumDesc.Name())
				stripped := stripEnumPrefixWithType(v, enumTypeName)

				// Mark this field if it was an _UNSPECIFIED enum
				if stripped == "" && v != "" {
					// The original value was non-empty but became empty after stripping
					// This means it was an _UNSPECIFIED enum
					unspecifiedFields[fieldPath] = true
				}

				return stripped
			}
		}

		return v

	default:
		return v
	}
}

// stripEnumPrefixWithType removes the enum type prefix using the known enum type name from schema
// Example: stripEnumPrefixWithType("USER_STATUS_ACTIVE", "UserStatus") -> "ACTIVE"
// Special case: _UNSPECIFIED values are treated as empty string (will be omitted or null in GraphQL)
func stripEnumPrefixWithType(protoEnumValue, enumTypeName string) string {
	// Convert enum type name to UPPER_SNAKE_CASE (matching protographic's logic)
	prefix := toUpperSnakeCase(enumTypeName) + "_"

	if after, ok := strings.CutPrefix(protoEnumValue, prefix); ok {
		stripped := after

		// Handle _UNSPECIFIED values: these are proto-only (value 0) and don't exist in GraphQL
		// Return empty string so they can be omitted or treated as null
		if stripped == "UNSPECIFIED" {
			return ""
		}

		return stripped
	}

	// If prefix doesn't match, return as-is (shouldn't happen with valid proto)
	return protoEnumValue
}

// toUpperSnakeCase converts a string to UPPER_SNAKE_CASE
// Example: "UserStatus" -> "USER_STATUS"
func toUpperSnakeCase(s string) string {
	// If already contains underscores or is all uppercase, just uppercase it
	if strings.Contains(s, "_") || s == strings.ToUpper(s) {
		return strings.ToUpper(s)
	}

	var result strings.Builder
	for i, r := range s {
		// Add underscore before uppercase letters (except first character)
		if i > 0 && r >= 'A' && r <= 'Z' {
			// Check if previous character was lowercase
			prev := rune(s[i-1])
			if prev >= 'a' && prev <= 'z' {
				result.WriteByte('_')
			}
		}
		result.WriteRune(r)
	}
	return strings.ToUpper(result.String())
}

// convertGraphQLResponseToProtoJSON is the inverse of convertProtoJSONToGraphQLVariables on the
// response path. It walks the GraphQL response data tree using the method's OUTPUT message
// descriptor and re-adds the proto enum type prefix to every bare GraphQL enum value so the
// downstream Vanguard transcoder can map it to the correct proto enum value
// (e.g. "HAPPY" -> "MOOD_HAPPY").
//
// Why only enums: every other GraphQL scalar already round-trips as valid proto3-JSON. Enums are
// the only type whose GraphQL representation (bare name) differs from the proto3-JSON canonical
// form (prefixed name) AND which the parser strictly rejects on mismatch.
//
// Like the request path, this is a no-op when the proto schema isn't available (e.g. in tests
// without a loaded descriptor) so behavior degrades gracefully to passthrough.
func (h *RPCHandler) convertGraphQLResponseToProtoJSON(serviceName, methodName string, responseJSON json.RawMessage) (json.RawMessage, error) {
	if len(responseJSON) == 0 {
		return json.RawMessage("{}"), nil
	}

	var responseData any
	if err := json.Unmarshal(responseJSON, &responseData); err != nil {
		return nil, fmt.Errorf("failed to unmarshal GraphQL response JSON: %w", err)
	}

	// Without a proto schema we can't know which fields are enums, so return as-is.
	if h.protoLoader == nil {
		return responseJSON, nil
	}

	method, err := h.protoLoader.GetMethod(serviceName, methodName)
	if err != nil {
		h.logger.Debug("method not found in proto loader, skipping response transformations",
			zap.String("service", serviceName),
			zap.String("method", methodName),
			zap.Error(err))
		return responseJSON, nil
	}

	messageDesc := method.OutputMessageDescriptor
	if messageDesc == nil {
		h.logger.Warn("output message descriptor is nil, skipping response transformations",
			zap.String("service", serviceName),
			zap.String("method", methodName))
		return responseJSON, nil
	}

	converted := h.addProtoEnumPrefixesRecursive(responseData, messageDesc)

	protoJSON, err := json.Marshal(converted)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal proto JSON response: %w", err)
	}

	return protoJSON, nil
}

// addProtoEnumPrefixesRecursive walks a decoded JSON value against a message descriptor and
// rewrites enum fields to their proto-prefixed value names. Field names are preserved as-is:
// protographic emits proto3-JSON camelCase that already matches the descriptor's JSON names.
func (h *RPCHandler) addProtoEnumPrefixesRecursive(data any, messageDesc protoreflect.MessageDescriptor) any {
	switch v := data.(type) {
	case map[string]any:
		result := make(map[string]any, len(v))
		for key, value := range v {
			var fieldDesc protoreflect.FieldDescriptor
			if messageDesc != nil {
				fieldDesc = getFieldByJSONName(messageDesc, key)
			}
			result[key] = h.addProtoEnumPrefixToValue(value, fieldDesc)
		}
		return result
	case []any:
		result := make([]any, len(v))
		for i, item := range v {
			result[i] = h.addProtoEnumPrefixesRecursive(item, messageDesc)
		}
		return result
	default:
		return data
	}
}

// addProtoEnumPrefixToValue handles a single field value: enums get the prefix re-added (handling
// both scalar and repeated enums), nested messages recurse with their own descriptor, and any other
// value passes through unchanged.
func (h *RPCHandler) addProtoEnumPrefixToValue(value any, fieldDesc protoreflect.FieldDescriptor) any {
	if fieldDesc == nil {
		return value
	}

	if enumDesc := getEnumType(fieldDesc); enumDesc != nil {
		switch v := value.(type) {
		case []any: // repeated enum
			result := make([]any, len(v))
			for i, item := range v {
				result[i] = h.addProtoEnumPrefixToValue(item, fieldDesc)
			}
			return result
		case string:
			return h.mapGraphQLEnumToProtoValue(v, enumDesc)
		case nil:
			// A null/absent enum maps to the proto zero value (*_UNSPECIFIED), the inverse
			// of the request path stripping *_UNSPECIFIED to "".
			return h.unspecifiedEnumValueName(enumDesc)
		default:
			return value
		}
	}

	if msgDesc := getMessageType(fieldDesc); msgDesc != nil {
		return h.addProtoEnumPrefixesRecursive(value, msgDesc)
	}

	return value
}

// mapGraphQLEnumToProtoValue re-adds the proto enum type prefix to a bare GraphQL enum value.
//
// It is descriptor-driven: it iterates the enum's declared values and strips each one's prefix
// with the same stripEnumPrefixWithType used on the request path, then matches against the GraphQL
// value. Driving the match off the descriptor (rather than recomputing the prefix from the value)
// keeps request and response paths symmetric and sidesteps any case-conversion mismatch between
// protographic's value naming and the router's toUpperSnakeCase.
//
// On a lookup miss the value is returned unchanged. The downstream proto3-JSON parse then rejects
// the unknown enum name with a hard error, which is the desired outcome - far better than silently
// substituting a wrong value or dropping the field.
func (h *RPCHandler) mapGraphQLEnumToProtoValue(graphqlValue string, enumDesc protoreflect.EnumDescriptor) string {
	if graphqlValue == "" {
		return h.unspecifiedEnumValueName(enumDesc)
	}

	enumTypeName := string(enumDesc.Name())
	values := enumDesc.Values()
	for i := 0; i < values.Len(); i++ {
		protoName := string(values.Get(i).Name())
		if stripEnumPrefixWithType(protoName, enumTypeName) == graphqlValue {
			return protoName
		}
	}

	h.logger.Warn("no proto enum value matched GraphQL response enum value",
		zap.String("enum", enumTypeName),
		zap.String("graphql_value", graphqlValue))
	return graphqlValue
}

// unspecifiedEnumValueName returns the name of the enum's zero value (proto convention: *_UNSPECIFIED).
func (h *RPCHandler) unspecifiedEnumValueName(enumDesc protoreflect.EnumDescriptor) string {
	if zero := enumDesc.Values().ByNumber(0); zero != nil {
		return string(zero.Name())
	}
	return ""
}

// makeCriticalGraphQLError creates a Connect error for GraphQL errors with no data (complete failure).
// This follows Relay's error classification pattern for critical errors.
func (h *RPCHandler) makeCriticalGraphQLError(errors []GraphQLError, code connect.Code, httpStatus int) error {
	// Serialize GraphQL errors to JSON for metadata
	errorsJSON, err := json.Marshal(errors)
	if err != nil {
		h.logger.Error("failed to marshal GraphQL errors", zap.Error(err))
		return connect.NewError(connect.CodeInternal, fmt.Errorf("failed to marshal GraphQL errors: %w", err))
	}

	// Create Connect error with CRITICAL classification
	connectErr := connect.NewError(
		code,
		fmt.Errorf("GraphQL operation failed: %s", errors[0].Message),
	)
	connectErr.Meta().Set(MetaKeyErrorClassification, ErrorClassificationCritical)
	connectErr.Meta().Set(MetaKeyGraphQLErrors, string(errorsJSON))
	connectErr.Meta().Set(MetaKeyHTTPStatus, fmt.Sprintf("%d", httpStatus))

	// Log all error messages
	var errorMessages []string
	for _, gqlErr := range errors {
		errorMessages = append(errorMessages, gqlErr.Message)
	}
	h.logger.Error("CRITICAL GraphQL errors - no data returned",
		zap.Strings("error_messages", errorMessages),
		zap.Int("error_count", len(errors)))

	return connectErr
}

// makePartialGraphQLError creates a Connect error for GraphQL errors with partial data (partial success).
// This follows Relay's pattern for field-level errors where some data was successfully retrieved.
func (h *RPCHandler) makePartialGraphQLError(errors []GraphQLError, data json.RawMessage, httpStatus int) error {
	// Serialize errors to JSON for metadata
	errorsJSON, err := json.Marshal(errors)
	if err != nil {
		h.logger.Error("failed to marshal GraphQL errors", zap.Error(err))
		return connect.NewError(connect.CodeInternal, fmt.Errorf("failed to marshal GraphQL errors: %w", err))
	}

	// Compact the partial data JSON to remove whitespace
	var compactData bytes.Buffer
	if err := json.Compact(&compactData, data); err == nil {
		data = compactData.Bytes()
	}

	// Create Connect error with PARTIAL classification
	connectErr := connect.NewError(
		connect.CodeUnknown, // Use Unknown for partial failures
		fmt.Errorf("GraphQL partial success with errors"),
	)
	connectErr.Meta().Set(MetaKeyErrorClassification, ErrorClassificationPartial)
	connectErr.Meta().Set(MetaKeyGraphQLErrors, string(errorsJSON))
	connectErr.Meta().Set(MetaKeyGraphQLPartialData, string(data))
	connectErr.Meta().Set(MetaKeyHTTPStatus, fmt.Sprintf("%d", httpStatus))

	// Log info for partial success (this is a valid GraphQL pattern)
	var errorMessages []string
	for _, gqlErr := range errors {
		errorMessages = append(errorMessages, gqlErr.Message)
	}
	h.logger.Info("PARTIAL GraphQL response - data returned with field errors",
		zap.Strings("error_messages", errorMessages),
		zap.Int("error_count", len(errors)),
		zap.Bool("has_partial_data", true))

	return connectErr
}

// executeGraphQL executes a GraphQL query against the router endpoint
func (h *RPCHandler) executeGraphQL(ctx context.Context, query string, variables json.RawMessage) ([]byte, error) {
	// Create the GraphQL request
	graphqlRequest := GraphQLRequest{
		Query:     query,
		Variables: variables,
	}

	var requestBody bytes.Buffer
	if err := json.NewEncoder(&requestBody).Encode(graphqlRequest); err != nil {
		return nil, fmt.Errorf("failed to marshal GraphQL request: %w", err)
	}

	// Create HTTP request
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.graphqlEndpoint, &requestBody)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP request: %w", err)
	}

	// Forward headers from the original RPC request
	reqHeaders, err := headersFromContext(ctx)
	if err != nil {
		h.logger.Debug("no headers in context", zap.Error(err))
	} else {
		// Copy headers, skipping those that shouldn't be forwarded
		for key, values := range reqHeaders {
			// Normalize header key to canonical form for case-insensitive comparison
			canonicalKey := http.CanonicalHeaderKey(key)
			if _, skip := headers.SkippedHeaders[canonicalKey]; skip {
				continue
			}
			for _, value := range values {
				req.Header.Add(key, value)
			}
		}
	}

	// Set required headers for GraphQL
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept", "application/json")

	// Execute the request
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute HTTP request: %w", err)
	}
	defer resp.Body.Close()

	// Read the response body
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	// Check for HTTP errors (non-2xx status codes)
	if resp.StatusCode != http.StatusOK {
		// Map HTTP status to Connect error code
		code := HTTPStatusToConnectCode(resp.StatusCode)

		// Log full response body server-side only
		h.logger.Error("HTTP error from GraphQL endpoint",
			zap.Int("status_code", resp.StatusCode),
			zap.String("connect_code", code.String()),
			zap.Int("response_body_length", len(responseBody)),
			zap.String("response_body", string(responseBody)))

		// Create Connect error with metadata
		// Note: We do NOT include the response body in client-facing metadata to prevent
		// leaking sensitive information (internal URLs, stack traces, auth tokens, etc.)
		connectErr := connect.NewError(code, fmt.Errorf("GraphQL request failed with HTTP %d", resp.StatusCode))
		connectErr.Meta().Set(MetaKeyErrorClassification, ErrorClassificationCritical)
		connectErr.Meta().Set(MetaKeyHTTPStatus, fmt.Sprintf("%d", resp.StatusCode))

		return nil, connectErr
	}

	// Parse the GraphQL response to check for errors
	var graphqlResponse GraphQLResponse
	if err := json.Unmarshal(responseBody, &graphqlResponse); err != nil {
		// If we can't parse it, return the raw response (backward compatibility)
		h.logger.Error("failed to parse GraphQL response",
			zap.Error(err),
			zap.Int("response_body_length", len(responseBody)))
		return nil, connect.NewError(connect.CodeInternal, ErrInternalServer)
	}

	// Check if we have GraphQL errors
	if len(graphqlResponse.Errors) > 0 {
		// Determine if this is CRITICAL or PARTIAL based on data presence
		// An empty object {} is valid data in GraphQL (e.g., when all fields are nullable and null)
		hasData := len(graphqlResponse.Data) > 0 && string(graphqlResponse.Data) != "null"

		// Unary ConnectRPC cannot stream incremental @defer payloads: map a pure
		// router negotiation rejection (no data + DEFER_BAD_HEADER) deterministically
		// to FailedPrecondition without misclassifying partial application responses.
		if h.enableConditionalPlanning && !hasData {
			for _, gqlErr := range graphqlResponse.Errors {
				if gqlErr.Extensions != nil {
					if codeStr, ok := gqlErr.Extensions["code"].(string); ok && codeStr == "DEFER_BAD_HEADER" {
						connectErr := connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("unary ConnectRPC does not support incremental @defer delivery"))
						connectErr.Meta().Set(MetaKeyErrorClassification, ErrorClassificationCritical)
						return nil, connectErr
					}
				}
			}
		}

		if !hasData {
			// CRITICAL: Errors with no data - complete failure
			return nil, h.makeCriticalGraphQLError(graphqlResponse.Errors, graphqlResponse.ConnectCode(), resp.StatusCode)
		}

		// PARTIAL: Errors with partial data - partial success
		return nil, h.makePartialGraphQLError(graphqlResponse.Errors, graphqlResponse.Data, resp.StatusCode)
	}

	// Success case: Return only the data field
	// The proto response message expects just the data payload: {...}
	// Not the GraphQL wrapper: {"data": {...}, "errors": [...]}
	if len(graphqlResponse.Data) > 0 && string(graphqlResponse.Data) != "null" {
		return graphqlResponse.Data, nil
	}

	// Edge case: No errors but also no data (empty response)
	// Return empty object to ensure valid JSON for proto unmarshaling
	// The caller (vanguard_service.go) expects non-nil JSON bytes
	return []byte("{}"), nil
}

// GetOperationCount returns the number of operations available
func (h *RPCHandler) GetOperationCount() int {
	if h.operationRegistry == nil {
		return 0
	}
	return h.operationRegistry.Count()
}

// needsTransformation checks if any field in the data needs transformation
// (either has graphql_variable_name option or contains _UNSPECIFIED enum values)
func (h *RPCHandler) needsTransformation(data any, messageDesc protoreflect.MessageDescriptor) bool {
	switch v := data.(type) {
	case map[string]any:
		for key, value := range v {
			var fieldDesc protoreflect.FieldDescriptor
			if messageDesc != nil {
				fieldDesc = getFieldByJSONName(messageDesc, key)
			}

			// Check if this field has a graphql_variable_name option
			if fieldDesc != nil {
				if graphqlVarName := getGraphQLVariableName(fieldDesc); graphqlVarName != "" {
					// Field needs renaming
					return true
				}

				// Check if field is an enum (handle scalar and repeated enum values)
				if enumDesc := getEnumType(fieldDesc); enumDesc != nil {
					switch ev := value.(type) {
					case string:
						if ev != "" {
							return true
						}
					case []any:
						for _, item := range ev {
							if s, ok := item.(string); ok && s != "" {
								return true
							}
						}
					}
				}

				// Recursively check nested messages
				if msgDesc := getMessageType(fieldDesc); msgDesc != nil {
					if h.needsTransformation(value, msgDesc) {
						return true
					}
				}
			}
		}
		return false
	case []any:
		// Check array elements
		for _, item := range v {
			if h.needsTransformation(item, messageDesc) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// getGraphQLVariableName extracts the graphql_variable_name field option if present
func getGraphQLVariableName(fieldDesc protoreflect.FieldDescriptor) string {
	if fieldDesc == nil {
		return ""
	}

	opts := fieldDesc.Options()
	if opts == nil {
		return ""
	}

	// Get the descriptor for the options message
	optsReflect := opts.ProtoReflect()
	if !optsReflect.IsValid() {
		return ""
	}

	// The graphql_variable_name option is defined in proto/com/wundergraph/connectrpc/options/v1/annotations.proto
	// Extension fields are stored in the message's extension fields, not in
	// the descriptor's Extensions(). We need to iterate through the actual
	// extension fields that are SET on this particular options instance.

	// Range over all fields that are actually set on this options message
	var result string
	optsReflect.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		// Check if this is the graphql_variable_name extension field
		if fd.IsExtension() && fd.Number() == GraphQLVariableNameFieldNumber {
			if v.IsValid() {
				result = v.String()
			}
			return false // Stop iteration
		}
		return true // Continue iteration
	})

	return result
}
