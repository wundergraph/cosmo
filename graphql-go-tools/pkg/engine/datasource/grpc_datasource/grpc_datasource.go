// Package grpcdatasource provides a GraphQL datasource implementation for gRPC services.
// It allows GraphQL servers to connect to gRPC backends and execute RPC calls
// as part of GraphQL query resolution.
//
// The package includes tools for parsing Protobuf definitions, building execution plans,
// and converting GraphQL queries into gRPC requests.
package grpcdatasource

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/cespare/xxhash/v2"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/metadata"
	protoref "google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

type fetchResult struct {
	kind            CallKind
	responseMessage *dynamicpb.Message
	response        *astjson.Value
	responsePath    ast.Path
	entityIndexMap  entityIndexMap
	skipped         bool
}

// Verify DataSource implements the resolve.DataSource interface
var _ resolve.DataSource = (*DataSource)(nil)

// DataSource implements the resolve.DataSource interface for gRPC services.
// It handles the conversion of GraphQL queries to gRPC requests and
// transforms the responses back to GraphQL format.
type DataSource struct {
	plan               *RPCExecutionPlan
	transport          RPCTransport
	mapping            *GRPCMapping
	federationConfigs  plan.FederationFieldConfigurations
	definition         *ast.Document
	disabled           bool
	useProtoReflect    bool
	isConditional      bool
	hasDynamicCond     bool
	hasAnyCondition    bool
	relevantConditions []resolve.ConditionID
	callConditions     []resolve.ConditionID
	programFingerprint uint64

	pool    *arena.Pool
	program *program
}

// IsConditional reports whether this gRPC/ConnectRPC datasource evaluates
// request-local compiled conditions from context (including constant-false RPCs).
func (d *DataSource) IsConditional() bool {
	return d.isConditional || d.hasAnyCondition
}

// RelevantConditionIDs returns the deduplicated ConditionIDs evaluated by this
// datasource's RPC calls.
func (d *DataSource) RelevantConditionIDs() []resolve.ConditionID {
	return d.relevantConditions
}

// RequestIdentity computes a deterministic, collision-free RenderedGRPCRequestIdentity
// fingerprint over this datasource's compiled RPC program AND the exact set of
// active RPC calls under mask, failing closed via EvalChecked if mask is incomplete.
func (d *DataSource) RequestIdentity(mask resolve.ConditionMask) (uint64, error) {
	h := xxhash.New()
	var buf [8]byte
	buf[0] = byte(d.programFingerprint)
	buf[1] = byte(d.programFingerprint >> 8)
	buf[2] = byte(d.programFingerprint >> 16)
	buf[3] = byte(d.programFingerprint >> 24)
	buf[4] = byte(d.programFingerprint >> 32)
	buf[5] = byte(d.programFingerprint >> 40)
	buf[6] = byte(d.programFingerprint >> 48)
	buf[7] = byte(d.programFingerprint >> 56)
	_, _ = h.Write(buf[:])

	for i, cid := range d.callConditions {
		active, err := mask.EvalChecked(cid)
		if err != nil {
			return 0, fmt.Errorf("gRPC request identity condition check failed for call %d: %w", i, err)
		}
		if active {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
	}
	return h.Sum64(), nil
}

type DataSourceConfig struct {
	// Operation is the GraphQL operation to plan.
	Operation *ast.Document
	// Definition is the GraphQL schema of the subgraph.
	Definition *ast.Document
	// Compiler holds the compiled protobuf schema.
	Compiler *RPCCompiler
	// SubgraphName is the name of the subgraph.
	SubgraphName string
	// Mapping maps GraphQL types and fields to gRPC messages and RPCs.
	Mapping *GRPCMapping
	// FederationConfigs holds the federation field configurations.
	FederationConfigs plan.FederationFieldConfigurations
	// Disabled returns an error instead of executing the operation.
	Disabled bool
	// UseProtoReflect builds gRPC requests with protoreflect instead of wire encoding.
	UseProtoReflect bool
	// FieldConditions and InlineFragmentConditions carry post-demand symbolic
	// execution conditions compiled for conditional planning mode.
	FieldConditions          map[int]resolve.SubgraphNodeCondition
	InlineFragmentConditions map[int]resolve.SubgraphNodeCondition
	// IsConditional marks that this datasource requires request-local ConditionMask
	// via resolve.ConditionsFromContext and fails closed if absent.
	IsConditional bool
}

// NewDataSource creates a new datasource with the given RPCTransport.
func NewDataSource(transport RPCTransport, config DataSourceConfig) (*DataSource, error) {
	// A disabled datasource only returns an error on Load.
	// It does not need a plan or a compiled program.
	if config.Disabled {
		return &DataSource{disabled: true}, nil
	}

	if config.Compiler == nil {
		return nil, fmt.Errorf("compiler is required")
	}

	planner, err := NewPlannerWithConditions(
		config.SubgraphName,
		config.Mapping,
		config.FederationConfigs,
		config.FieldConditions,
		config.InlineFragmentConditions,
	)
	if err != nil {
		return nil, err
	}
	rpcPlan, err := planner.PlanOperation(config.Operation, config.Definition)
	if err != nil {
		return nil, err
	}
	prog, err := compileProgram(rpcPlan, config.Compiler.runtime)
	if err != nil {
		return nil, err
	}

	var relevant []resolve.ConditionID
	callConditions := make([]resolve.ConditionID, len(rpcPlan.Calls))
	seenCond := make(map[resolve.ConditionID]struct{})
	hasDynamicCond := false
	hasAnyCond := false
	fp := xxhash.New()
	_, _ = fp.WriteString(config.SubgraphName)
	_, _ = fp.Write([]byte{0})
	for i := range rpcPlan.Calls {
		call := &rpcPlan.Calls[i]
		cid := call.ConditionID
		callConditions[i] = cid
		_, _ = fp.WriteString(call.ServiceName)
		_, _ = fp.Write([]byte{0})
		_, _ = fp.WriteString(call.MethodName)
		_, _ = fp.Write([]byte{0, byte(call.Kind)})
		_, _ = fp.WriteString(call.ResponsePath.String())
		_, _ = fp.Write([]byte{0})
		if cid != resolve.ConditionAlwaysTrue {
			hasAnyCond = true
			if cid >= 2 {
				hasDynamicCond = true
			}
			if _, seen := seenCond[cid]; !seen {
				seenCond[cid] = struct{}{}
				relevant = append(relevant, cid)
			}
		}
	}

	return &DataSource{
		plan:               rpcPlan,
		transport:          transport,
		mapping:            config.Mapping,
		definition:         config.Definition,
		federationConfigs:  config.FederationConfigs,
		disabled:           config.Disabled,
		useProtoReflect:    config.UseProtoReflect,
		isConditional:      config.IsConditional && hasDynamicCond,
		hasDynamicCond:     hasDynamicCond,
		hasAnyCondition:    hasAnyCond,
		relevantConditions: relevant,
		callConditions:     callConditions,
		programFingerprint: fp.Sum64(),
		pool:               arena.NewArenaPool(),
		program:            prog,
	}, nil
}

// CanBorrowFetchInput applies only to the unwrapped source. Load waits for
// all fetches and marshals both successful and error responses into new slices.
func (d *DataSource) CanBorrowFetchInput(source resolve.DataSource) bool {
	return source == d
}

// Load implements resolve.DataSource interface.
// It processes the input JSON data to make gRPC calls and returns
// the response data.
//
// Headers are converted to gRPC metadata and are part of gRPC calls.
//
// The input is expected to contain the necessary information to make
// a gRPC call, including service name, method name, and request data.
func (d *DataSource) Load(ctx context.Context, headers http.Header, input []byte) (data []byte, err error) {
	// If the datasource is disabled we will return an error message instead of executing the query.
	if d.disabled {
		return newJSONBuilder(nil, d.mapping).writeErrorBytes(fmt.Errorf("gRPC / connect datasource needs to be enabled to be used")), nil
	}

	// If the transport is nil we will return the following error message instead
	if d.transport == nil {
		return nil, fmt.Errorf("gRPC / connect configuration requires an rpc transport")
	}

	// convert headers to grpc metadata and attach to ctx
	if len(headers) > 0 {
		// assume that each header has exactly one value for default pairs size
		pairs := make([]string, 0, len(headers)*2)
		for headerName, headerValues := range headers {
			headerName = strings.ToLower(headerName)
			for _, v := range headerValues {
				pairs = append(pairs, headerName, v)
			}
		}
		ctx = metadata.AppendToOutgoingContext(ctx, pairs...)
	}

	switch d.transport.(type) {
	case *grpcTransport:
		return d.loadWithGRPC(ctx, input)
	default:
		return d.loadWithConnect(ctx, input)
	}
}

func (d *DataSource) loadWithGRPC(ctx context.Context, input []byte) (data []byte, err error) {
	builder := wireRequestBuilder
	if d.useProtoReflect {
		builder = messageRequestBuilder
	}

	return d.execute(ctx, input, builder)
}

// loadWithConnect is the Connect-style load path. It walks the precompiled
// program stages (same as loadWithGRPC) but builds real protoref.Message values
// instead of raw wire bytes, so transports that need proto.Marshal /
// protojson.Marshal (e.g. the Connect client) can serialize them directly.
func (d *DataSource) loadWithConnect(ctx context.Context, input []byte) (data []byte, err error) {
	return d.execute(ctx, input, messageRequestBuilder)
}

// execute walks the precompiled program stages, running each stage's fetches in
// parallel via runFetch and merging their responses into a single result object.
// The only thing that varies between transports is buildRequest.
func (d *DataSource) execute(ctx context.Context, input []byte, buildRequest requestBuilder) (data []byte, err error) {
	var poolItems []*arena.PoolItem
	defer func() {
		d.pool.ReleaseMany(poolItems)
	}()

	item := d.acquirePoolItem(input, 0)
	poolItems = append(poolItems, item)

	value, err := astjson.ParseBytesWithArena(item.Arena, input)
	if err != nil {
		return nil, err
	}

	if value.Exists("body") {
		value = value.Get("body")
	}

	astJsonVariables := value.Get("variables")
	builder := newJSONBuilder(item.Arena, d.mapping)

	// Fail closed when conditional RPC execution requires request-local ConditionMask,
	// and validate EVERY fetch condition via EvalChecked BEFORE starting any RPC stage!
	var condMask resolve.ConditionMask
	if d.isConditional || d.hasDynamicCond {
		var ok bool
		condMask, ok = resolve.ConditionsFromContext(ctx)
		if !ok {
			return nil, errors.New("conditional gRPC execution requires evaluated conditions in context")
		}
	} else {
		condMask = resolve.ConstantOnlyConditionMask()
	}

	if d.isConditional || d.hasAnyCondition {
		for _, stage := range d.program.stages {
			for i := range stage.fetches {
				if _, err := condMask.EvalChecked(stage.fetches[i].conditionID); err != nil {
					return nil, fmt.Errorf("conditional gRPC condition mask validation failed for %s: %w", stage.fetches[i].methodName, err)
				}
			}
		}
	}

	root := astjson.ObjectValue(nil)
	callMap := make(map[int]fetchResult)

	for _, stage := range d.program.stages {
		results := make([]fetchResult, len(stage.fetches))

		errGrp, errCtx := errgroup.WithContext(ctx)

		for i, fetch := range stage.fetches {
			// Skip inactive RPC calls before allocating an arena or invoking transport.
			if fetch.conditionID != resolve.ConditionAlwaysTrue && !condMask.IsTrue(fetch.conditionID) {
				results[i] = fetchResult{
					kind:         fetch.kind,
					responsePath: fetch.responsePath,
					skipped:      true,
				}
				continue
			}

			// Each fetch gets its own arena so the request builder and
			// marshalResponseJSON never share allocator state across goroutines.
			fetchItem := d.acquirePoolItem(input, fetch.id+1)
			poolItems = append(poolItems, fetchItem)
			fetchBuilder := newJSONBuilder(fetchItem.Arena, d.mapping)

			errGrp.Go(func() error {
				result, err := d.runFetch(
					errCtx,
					&fetch,
					fetchItem.Arena,
					fetchBuilder,
					callMap,
					astJsonVariables,
					buildRequest,
				)
				if err != nil {
					return err
				}
				results[i] = result
				return nil
			})
		}

		if err := errGrp.Wait(); err != nil {
			return builder.writeErrorBytes(err), nil
		}

		// Populate callMap and merge into root serially — no concurrent map access.
		for i, result := range results {
			callMap[stage.fetches[i].id] = result

			if result.skipped {
				continue
			}

			switch result.kind {
			case CallKindResolve, CallKindRequired:
				err = builder.mergeWithPath(root, result.response, result.responsePath, result.entityIndexMap)
			default:
				root, err = builder.mergeValues(root, result)
			}
			if err != nil {
				return builder.writeErrorBytes(err), nil
			}
		}
	}

	resultValue := builder.toDataObject(root)
	return resultValue.MarshalTo(nil), err
}

// runFetch executes one fetch: build request → invoke transport → marshal response → validate entity.
// The caller owns the per-fetch arena and builder so parallel callers do not share allocator state.
func (d *DataSource) runFetch(
	ctx context.Context,
	fetch *fetchProgram,
	a arena.Arena,
	fetchBuilder *jsonBuilder,
	callMap map[int]fetchResult,
	astJsonVariables *astjson.Value,
	buildRequest requestBuilder,
) (_ fetchResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			// The error is sent to the client. Do not include the panic value.
			err = errors.New("internal error during gRPC call")
		}
	}()

	request, skip, err := buildRequest(a, fetch, callMap, astJsonVariables)
	if err != nil {
		return fetchResult{}, err
	}

	if skip {
		return fetchResult{
			kind:         fetch.kind,
			responsePath: fetch.responsePath,
			skipped:      true,
		}, nil
	}

	responseMessage := dynamicpb.NewMessage(fetch.response.responseType.desc)
	if err := d.transport.Invoke(ctx, fetch.methodFullName, request, responseMessage); err != nil {
		return fetchResult{}, err
	}

	responseJson, err := fetchBuilder.marshalResponseJSON(&fetch.response.rpcMessage, responseMessage)
	if err != nil {
		return fetchResult{}, err
	}

	result := fetchResult{
		kind:            fetch.kind,
		response:        responseJson,
		responseMessage: responseMessage,
		responsePath:    fetch.responsePath,
	}

	// A resolver below _entities only gets the entities of one type as context.
	// It uses the index map of the call it depends on to find these entities in the response.
	if fetch.kind == CallKindResolve {
		result.entityIndexMap = callMap[fetch.dependentCall.ID].entityIndexMap
	}

	// Entity and required calls only get the representations of one entity type.
	// The index map gives the position of each result in the _entities array.
	switch fetch.kind {
	case CallKindEntity:
		// The number of entities must match the number of representations of the type.
		// mergeEntities uses the index map to place each entity.
		representations := getRepresentations(astJsonVariables)
		if err := validateEntityResponse(responseJson, fetch.requestedEntityType, representations); err != nil {
			return fetchResult{}, err
		}
		result.entityIndexMap = newEntityIndexMap(fetch.requestedEntityType, representations)
	case CallKindRequired:
		// A required call only gets the representations of its own entity type.
		// mergeWithPath checks that the number of results matches.
		result.entityIndexMap = newEntityIndexMap(fetch.requestedEntityType, getRepresentations(astJsonVariables))
	}

	return result, nil
}

func (d *DataSource) acquirePoolItem(input []byte, index int) *arena.PoolItem {
	keyGen := xxhash.New()
	_, _ = keyGen.Write(input)
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(index))
	_, _ = keyGen.Write(b[:])
	key := keyGen.Sum64()
	item := d.pool.Acquire(key)
	return item
}

// requestBuilder produces the per-fetch request value passed to RPCTransport.Invoke.
// loadWithGRPC supplies wireRequestBuilder (pre-encoded bytes wrapped in PreWiredInputMessage);
// loadWithConnect supplies messageRequestBuilder (a populated protoref.Message).
type requestBuilder func(a arena.Arena, fetch *fetchProgram, callMap map[int]fetchResult, requestVariables *astjson.Value) (any, bool, error)

// entityRequestVariables returns the request variables for an entity or a required call.
// They only keep the representations of the requested entity type.
// A call without these representations has nothing to resolve, so it is skipped.
func entityRequestVariables(a arena.Arena, fetch *fetchProgram, variables *astjson.Value) (*astjson.Value, bool) {
	if fetch.requestedEntityType == "" {
		return variables, false
	}

	filtered := filterRepresentations(a, variables, fetch.requestedEntityType)
	return filtered, len(getRepresentations(filtered)) == 0
}

// wireRequestBuilder builds a pre-encoded gRPC request for the fetch, ready to be
// handed to RPCTransport.Invoke via PreWiredInputMessage.
func wireRequestBuilder(a arena.Arena, fetch *fetchProgram, callMap map[int]fetchResult, requestVariables *astjson.Value) (any, bool, error) {
	var buffer []byte
	var err error

	switch fetch.kind {
	case CallKindStandard:
		buffer, err = fetch.request.createProtoWire(requestVariables)
		if err != nil {
			return nil, false, err
		}
	case CallKindEntity, CallKindRequired:
		var skip bool
		requestVariables, skip = entityRequestVariables(a, fetch, requestVariables)
		if skip {
			return nil, true, nil
		}

		buffer, err = fetch.request.createProtoWire(requestVariables)
		if err != nil {
			return nil, false, err
		}
	case CallKindResolve:
		contextFetch, found := callMap[fetch.dependentCall.ID]
		if !found {
			return nil, false, fmt.Errorf("context fetch not found for dependent call %d", fetch.dependentCall.ID)
		}

		if contextFetch.responseMessage == nil || contextFetch.skipped {
			return nil, true, nil
		}

		buffer, err = fetch.request.createProtoWireWithContext(a, requestVariables, contextFetch.responseMessage)
		if err != nil {
			if errors.Is(err, errShouldSkip) {
				return nil, true, nil
			}

			return nil, false, err
		}
	}

	return NewPreWiredInputMessage(buffer), false, nil
}

// messageRequestBuilder is the proto-message counterpart of wireRequestBuilder. It
// dispatches on fetch.kind and returns a populated dynamicpb message ready to
// be marshaled by a Connect-style transport.
func messageRequestBuilder(a arena.Arena, fetch *fetchProgram, callMap map[int]fetchResult, requestVariables *astjson.Value) (any, bool, error) {
	var message protoref.Message
	var err error

	switch fetch.kind {
	case CallKindStandard:
		message, err = fetch.request.createProtoMessage(requestVariables)
		if err != nil {
			return nil, false, err
		}
	case CallKindEntity, CallKindRequired:
		var skip bool
		requestVariables, skip = entityRequestVariables(a, fetch, requestVariables)
		if skip {
			return nil, true, nil
		}

		message, err = fetch.request.createProtoMessage(requestVariables)
		if err != nil {
			return nil, false, err
		}
	case CallKindResolve:
		contextFetch, found := callMap[fetch.dependentCall.ID]
		if !found {
			return nil, false, fmt.Errorf("context fetch not found for dependent call %d", fetch.dependentCall.ID)
		}

		if contextFetch.responseMessage == nil || contextFetch.skipped {
			return nil, true, nil
		}

		message, err = fetch.request.createProtoMessageWithContext(a, requestVariables, contextFetch.responseMessage)
		if err != nil {
			if errors.Is(err, errShouldSkip) {
				return nil, true, nil
			}
			return nil, false, err
		}
	}

	return message, false, nil
}

// LoadWithFiles implements resolve.DataSource interface.
// Similar to Load, but handles file uploads if needed.
//
// Note: File uploads are typically not part of gRPC, so this method
// might not be applicable for most gRPC use cases.
//
// Currently unimplemented.
func (d *DataSource) LoadWithFiles(ctx context.Context, headers http.Header, input []byte, files []*httpclient.FileUpload) (data []byte, err error) {
	panic("unimplemented")
}
