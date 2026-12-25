package graphql_datasource

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/buger/jsonparser"
	"github.com/cespare/xxhash/v2"
	"github.com/jensneuse/abstractlogger"
	"github.com/pkg/errors"
	"github.com/tidwall/sjson"
	"google.golang.org/grpc"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astminify"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvalidation"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	grpcdatasource "github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/grpc_datasource"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/escape"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/quotes"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

var (
	DefaultPostProcessingConfiguration = resolve.PostProcessingConfiguration{
		SelectResponseDataPath:   []string{"data"},
		SelectResponseErrorsPath: []string{"errors"},
	}
	EntitiesPostProcessingConfiguration = resolve.PostProcessingConfiguration{
		SelectResponseDataPath:   []string{"data", "_entities"},
		SelectResponseErrorsPath: []string{"errors"},
	}
	SingleEntityPostProcessingConfiguration = resolve.PostProcessingConfiguration{
		SelectResponseDataPath:   []string{"data", "_entities", "0"},
		SelectResponseErrorsPath: []string{"errors"},
	}
)

// Planner creates the subgraph operation.
type Planner[T Configuration] struct {
	id                                   int
	debug                                bool
	enableDebugPrintQueryPlan            bool
	includeQueryPlanInFetchConfiguration bool
	queryPlan                            *resolve.QueryPlan

	visitor                            *plan.Visitor
	dataSourceConfig                   plan.DataSourceConfiguration[T]
	dataSourcePlannerConfig            plan.DataSourcePlannerConfiguration
	config                             Configuration
	upstreamOperation                  *ast.Document
	upstreamVariables                  []byte
	upstreamVariablesList              []resolve.SubgraphVariable
	recordUpstreamVariables            bool
	representationsVariableNameCached  string
	nodes                              []ast.Node
	selectionSetDepths                 []int // selectionSetDepths - holds the length of nodes before each entered selection set
	variables                          resolve.Variables
	lastFieldEnclosingTypeName         string
	fetchClient                        *http.Client
	subscriptionClient                 GraphQLSubscriptionClient
	rootTypeName                       string // rootTypeName - holds name of top level type
	rootFieldName                      string // rootFieldName - holds name of root type field
	rootFieldRef                       int    // rootFieldRef - holds ref of root type field
	argTypeRef                         int    // argTypeRef - holds current argument type ref from the definition
	currentVariableDefinition          int
	addDirectivesToVariableDefinitions map[int][]int
	insideCustomScalarField            bool
	customScalarFieldRef               int
	parentTypeNodes                    []ast.Node

	// propagatedOperationName is non-empty when the operation name is propagated
	// to the downstream subgraph fetch.
	propagatedOperationName string

	// federation

	addedInlineFragments map[onTypeInlineFragment]struct{}
	hasFederationRoot    bool
	hasFieldRename       bool

	minifier *astminify.Minifier

	// gRPC / Connect
	rpcTransport grpcdatasource.RPCTransport

	printKitPool *sync.Pool

	// Conditional planning state for this fetch's upstream AST.
	fieldConditions          map[int]resolve.SubgraphNodeCondition
	inlineFragmentConditions map[int]resolve.SubgraphNodeCondition
	hasConditionalSelections bool

	repeatedFields map[int]struct{} // fields of the upstream operation that repeat an earlier one
}

func (p *Planner[T]) EnableSubgraphRequestMinifier() {
	p.minifier = astminify.NewMinifier()
}

type onTypeInlineFragment struct {
	TypeCondition string
	SelectionSet  int
}

func (p *Planner[T]) SetID(id int) {
	p.id = id
}

func (p *Planner[T]) ID() (id int) {
	return p.id
}

func (p *Planner[T]) EnableDebug() {
	p.debug = true
}

func (p *Planner[T]) EnableDebugQueryPlanLogging() {
	p.enableDebugPrintQueryPlan = true
}

func (p *Planner[T]) IncludeQueryPlanInFetchConfiguration() {
	p.includeQueryPlanInFetchConfiguration = true
}

func (p *Planner[T]) parentNodeIsAbstract() bool {
	if len(p.parentTypeNodes) < 2 {
		return false
	}
	parentTypeNode := p.parentTypeNodes[len(p.parentTypeNodes)-2]
	return parentTypeNode.Kind.IsAbstractType()
}

func (p *Planner[T]) EnterVariableDefinition(ref int) {
	p.currentVariableDefinition = ref
}

func (p *Planner[T]) LeaveVariableDefinition(_ int) {
	p.currentVariableDefinition = -1
}

func (p *Planner[T]) EnterDirective(ref int) {
	parent := p.nodes[len(p.nodes)-1]
	if parent.Kind == ast.NodeKindOperationDefinition && p.currentVariableDefinition != -1 {
		p.addDirectivesToVariableDefinitions[p.currentVariableDefinition] = append(p.addDirectivesToVariableDefinitions[p.currentVariableDefinition], ref)
		return
	}
	p.addDirectiveToNode(ref, parent)
}

func (p *Planner[T]) addDirectiveToNode(directiveRef int, node ast.Node) {
	dirNameBytes := p.visitor.Operation.DirectiveNameBytes(directiveRef)
	// do not propagate internal directives to upstream query document
	if bytes.Equal(dirNameBytes, literal.DEFER_INTERNAL) {
		return
	}
	// In conditional planning mode, router-evaluated @skip, @include, and @defer
	// directives are consumed by the router and never forwarded to subgraphs.
	if p.dataSourcePlannerConfig.Options.EnableConditionalPlanning {
		if bytes.Equal(dirNameBytes, literal.SKIP) ||
			bytes.Equal(dirNameBytes, literal.INCLUDE) ||
			bytes.Equal(dirNameBytes, literal.DEFER) {
			return
		}
	}

	directiveName := p.visitor.Operation.DirectiveNameString(directiveRef)
	operationType := ast.OperationTypeQuery
	if !p.dataSourcePlannerConfig.IsNested {
		operationType = p.visitor.Operation.OperationDefinitions[p.visitor.Walker.Ancestors[0].Ref].OperationType
	}
	if !p.visitor.Definition.DirectiveIsAllowedOnNodeKind(directiveName, node.Kind, operationType) {
		return
	}
	upstreamDirectiveName := p.dataSourceConfig.DirectiveConfigurations().RenameTypeNameOnMatchStr(directiveName)

	upstreamSchema, err := p.config.UpstreamSchema()
	if err != nil {
		p.stopWithError(errors.WithStack(fmt.Errorf("failed to get upstream schema: %w", err)))
	}

	if !upstreamSchema.DirectiveIsAllowedOnNodeKind(upstreamDirectiveName, node.Kind, operationType) {
		return
	}
	upstreamDirective := p.visitor.Importer.ImportDirectiveWithRename(directiveRef, upstreamDirectiveName, p.visitor.Operation, p.upstreamOperation)
	p.upstreamOperation.AddDirectiveToNode(upstreamDirective, node)

	// The directive is allowed on the node, so we know it exists.
	directive := p.visitor.Operation.Directives[directiveRef]

	var variables []ast.Value

	if p.dataSourcePlannerConfig.Options.EnableConditionalPlanning {
		// Collect all variable arguments (including variables nested inside lists/input objects).
		var collectVars func(val ast.Value)
		collectVars = func(val ast.Value) {
			switch val.Kind {
			case ast.ValueKindVariable:
				variables = append(variables, val)
			case ast.ValueKindList:
				for _, itemRef := range p.visitor.Operation.ListValues[val.Ref].Refs {
					collectVars(p.visitor.Operation.Values[itemRef])
				}
			case ast.ValueKindObject:
				for _, fieldRef := range p.visitor.Operation.ObjectValues[val.Ref].Refs {
					collectVars(p.visitor.Operation.ObjectFields[fieldRef].Value)
				}
			}
		}
		if directive.HasArguments {
			for _, argument := range directive.Arguments.Refs {
				collectVars(p.visitor.Operation.ArgumentValue(argument))
			}
		}
	} else if directive.HasArguments {
		for _, argument := range directive.Arguments.Refs {
			value := p.visitor.Operation.ArgumentValue(argument)
			if value.Kind == ast.ValueKindVariable {
				variables = append(variables, value)
			}
		}
	}

	// Process each variable, adding it to the upstream operation and
	// variables, if it hasn't already been added. Note: instead of looking
	// up the type of the corresponding argument on the directive definition,
	// this code assumes the type of the variable as defined in the operation
	// is correct and uses the same (possibly mapped) type for the upstream
	// operation.
	for _, value := range variables {
		variableName := p.visitor.Operation.VariableValueNameBytes(value.Ref)

		for _, i := range p.visitor.Operation.OperationDefinitions[p.visitor.Walker.Ancestors[0].Ref].VariableDefinitions.Refs {
			// Find the variable declaration in the downstream operation.
			ref := p.visitor.Operation.VariableDefinitions[i].VariableValue.Ref
			if !p.visitor.Operation.VariableValueNameBytes(ref).Equals(variableName) {
				continue
			}

			// Look up the variable type.
			variableType := p.visitor.Operation.VariableDefinitions[i].Type
			typeName := p.visitor.Operation.ResolveTypeNameString(variableType)

			contextVariable := &resolve.ContextVariable{
				Path:     []string{string(variableName)},
				Renderer: resolve.NewJSONVariableRenderer(),
			}

			// Try to add the variable to the set of upstream variables.
			contextVariableName, exists := p.variables.AddVariable(contextVariable)

			// If the variable already exists, it also already exists in the
			// upstream operation; there's nothing to add!
			if exists {
				continue
			}

			// Add the variable to the upstream operation. Be sure to map the
			// downstream type to the upstream type, if needed.
			upstreamVariable := p.upstreamOperation.ImportVariableValue(variableName)
			upstreamTypeName := p.visitor.Config.Types.RenameTypeNameOnMatchStr(typeName)
			importedType := p.visitor.Importer.ImportTypeWithRename(p.visitor.Operation.VariableDefinitions[i].Type, p.visitor.Operation, p.upstreamOperation, upstreamTypeName)
			p.upstreamOperation.AddVariableDefinitionToOperationDefinition(p.nodes[0].Ref, upstreamVariable, importedType)

			// Also copy any variable directives in the downstream operation to
			// the upstream operation.
			if add, ok := p.addDirectivesToVariableDefinitions[i]; ok {
				for _, directive := range add {
					p.addDirectiveToNode(directive, ast.Node{Kind: ast.NodeKindVariableDefinition, Ref: i})
				}
			}

			// And finally add the variable to the upstream variables JSON.
			p.upstreamVariables, _ = p.setUpstreamVariable(p.upstreamVariables, string(variableName), []byte(contextVariableName))
		}
	}
}

func (p *Planner[T]) DownstreamResponseFieldAlias(downstreamFieldRef int) (alias string, exists bool) {
	// If there's no alias but the downstream Query re-uses the same path on different root fields,
	// we rewrite the downstream Query using an alias so that we can have an aliased Query to the upstream
	// while keeping a non aliased Query to the downstream but with a path rewrite on an existing root field.

	fieldName := p.visitor.Operation.FieldNameUnsafeString(downstreamFieldRef)

	if p.visitor.Operation.FieldAliasIsDefined(downstreamFieldRef) {
		return "", false
	}

	typeName := p.visitor.Walker.EnclosingTypeDefinition.NameString(p.visitor.Definition)
	for i := range p.visitor.Config.Fields {
		if p.visitor.Config.Fields[i].TypeName == typeName &&
			p.visitor.Config.Fields[i].FieldName == fieldName &&
			len(p.visitor.Config.Fields[i].Path) == 1 {

			if p.visitor.Config.Fields[i].Path[0] != fieldName {
				aliasBytes := p.visitor.Operation.FieldNameBytes(downstreamFieldRef)
				return string(aliasBytes), true
			}
			break
		}
	}
	return "", false
}

func (p *Planner[T]) Register(visitor *plan.Visitor, configuration plan.DataSourceConfiguration[T], dataSourcePlannerConfiguration plan.DataSourcePlannerConfiguration) error {

	p.visitor = visitor
	p.visitor.Walker.RegisterDocumentVisitor(p)
	p.visitor.Walker.RegisterFieldVisitor(p)
	p.visitor.Walker.RegisterOperationDefinitionVisitor(p)
	p.visitor.Walker.RegisterSelectionSetVisitor(p)
	p.visitor.Walker.RegisterEnterArgumentVisitor(p)
	p.visitor.Walker.RegisterInlineFragmentVisitor(p)
	p.visitor.Walker.RegisterEnterDirectiveVisitor(p)
	p.visitor.Walker.RegisterVariableDefinitionVisitor(p)

	p.dataSourcePlannerConfig = dataSourcePlannerConfiguration
	p.dataSourceConfig = configuration
	p.config = Configuration(configuration.CustomConfiguration())

	return nil
}

// buildUpstreamVariablesAndOperation prints the upstream operation and merges
// any operation-level variable defaults into the recorded upstream variables,
// returning the assembled body.variables bytes alongside the printed operation.
// It performs the variable-recording side effects (setUpstreamVariable); the
// envelope assembly itself is done by httpclient.AssembleGraphQLRequestInput.
func (p *Planner[T]) buildUpstreamVariablesAndOperation() (variables, operation []byte) {
	opBytes, opVarsBytes := p.printOperation()
	upstreamVariables := p.upstreamVariables

	if opVarsBytes != nil {
		err := jsonparser.ObjectEach(opVarsBytes, func(key, value []byte, dataType jsonparser.ValueType, offset int) (err error) {
			// These values are literals of the operation, not templates.
			value = escape.TemplateDelimiters(value)
			if dataType == jsonparser.String {
				upstreamVariables, err = p.setUpstreamVariable(upstreamVariables, string(key), quotes.WrapBytes(value))
			} else {
				upstreamVariables, err = p.setUpstreamVariable(upstreamVariables, string(key), value)
			}
			return err
		})
		if err != nil {
			p.stopWithError(errors.WithStack(fmt.Errorf("createInputForQuery: failed to copy additional variables: %w", err)))
			return nil, nil
		}
	}

	return upstreamVariables, opBytes
}

// setUpstreamVariable writes a top-level body.variables entry and, when
// recording for MultiFetch or entity reuse, mirrors it into upstreamVariablesList in write
// order with replace-in-slot semantics on duplicate names. The synthetic
// representations key is renamed away from any client variable of the same name
// (see representationsVariableName), so a duplicate write to that slot cannot
// occur.
func (p *Planner[T]) setUpstreamVariable(target []byte, name string, raw []byte) ([]byte, error) {
	out, err := sjson.SetRawBytes(target, name, raw)
	if err != nil {
		return out, err
	}
	if p.recordUpstreamVariables || (p.dataSourcePlannerConfig.Options.EnableEntityReuse && name != p.representationsVariableNameCached) {
		value := make([]byte, len(raw))
		copy(value, raw)
		for i := range p.upstreamVariablesList {
			if p.upstreamVariablesList[i].Name == name {
				p.upstreamVariablesList[i].Value = value
				return out, nil
			}
		}
		p.upstreamVariablesList = append(p.upstreamVariablesList, resolve.SubgraphVariable{Name: name, Value: value})
	}
	return out, nil
}

func (p *Planner[T]) createInputForQuery() (input, operation []byte) {
	upstreamVariables, opBytes := p.buildUpstreamVariablesAndOperation()

	input = httpclient.SetInputBodyWithPath(input, upstreamVariables, "variables")
	input = httpclient.SetInputQuery(input, opBytes)

	return input, opBytes
}

func (p *Planner[T]) ConfigureFetch() resolve.FetchConfiguration {
	if p.config.fetch == nil && p.config.grpc == nil {
		p.stopWithError(errors.WithStack(errors.New("ConfigureFetch: fetch and grpc configuration is empty")))
		return resolve.FetchConfiguration{}
	}

	variables, operation := p.buildUpstreamVariablesAndOperation()

	var header []byte
	var fetchURL, fetchMethod string
	if p.config.fetch != nil {
		var err error
		header, err = json.Marshal(p.config.fetch.Header)
		if err != nil {
			p.stopWithError(errors.WithStack(fmt.Errorf("ConfigureFetch: failed to marshal header: %w", err)))
			return resolve.FetchConfiguration{}
		}
		fetchURL = p.config.fetch.URL
		fetchMethod = p.config.fetch.Method
	}

	requiresEntityFetch := p.requiresEntityFetch()
	requiresEntityBatchFetch := p.requiresEntityBatchFetch()

	// When MultiFetch recording is on for an entity fetch, or when conditional
	// rendering is active (Tier 2 SubgraphQueryTemplate), defer input assembly
	// to the unified postprocess/render_subgraph_inputs finalization seam.
	deferInput := (p.recordUpstreamVariables && (requiresEntityFetch || requiresEntityBatchFetch)) ||
		(p.config.grpc == nil && (p.hasConditionalSelections || (p.dataSourcePlannerConfig.Options.EnableConditionalPlanning && p.visitor.HasDefers())))
	deferGRPC := p.config.grpc != nil && p.dataSourcePlannerConfig.Options.EnableConditionalPlanning

	var input []byte
	if !deferInput {
		input = httpclient.AssembleGraphQLRequestInput(variables, operation, header, fetchURL, fetchMethod)
	}

	postProcessing := DefaultPostProcessingConfiguration

	switch {
	case requiresEntityFetch:
		postProcessing = SingleEntityPostProcessingConfiguration
	case requiresEntityBatchFetch:
		postProcessing = EntitiesPostProcessingConfiguration
	}

	var dataSource resolve.DataSource
	if !deferGRPC {
		dataSource = &Source{httpClient: p.fetchClient}
	}

	var grpcCompile resolve.SubgraphGRPCCompileFunc
	if p.config.grpc != nil {
		if deferGRPC {
			// Move grpcdatasource.NewDataSource to the unified post-demand
			// finalization seam in postprocess/render_subgraph_inputs so it
			// receives final settled conditions and skips Tier 1/2 GraphQL pruning.
			// Keep dataSource nil so a compile failure can NEVER fall back to HTTP POST!
			rpcTransport := p.rpcTransport
			upstreamSchemaAst := p.config.schemaConfiguration.upstreamSchemaAst
			grpcCfg := p.config.grpc
			fedConfigs := p.dataSourcePlannerConfig.RequiredFields
			subgraphName := p.dataSourceConfig.Name()
			grpcCompile = func(op *resolve.SubgraphOperation, _ *resolve.FetchDependencies) (resolve.DataSource, error) {
				if op == nil || op.Document == nil {
					return nil, errors.New("deferred gRPC compilation requires upstream operation document")
				}
				// Extract inline literal arguments ONLY (never run field merging or
				// deduplication here, which would collapse duplicate conditional
				// resolver fields and break op.FieldConditions AST references).
				extractWalker := astvisitor.NewWalkerWithID(8, "GRPCExtractVariablesOnly")
				astnormalization.ExtractVariablesOnly(&extractWalker)
				var normReport operationreport.Report
				extractWalker.Walk(op.Document, upstreamSchemaAst, &normReport)
				if normReport.HasErrors() {
					return nil, fmt.Errorf("deferred gRPC variable extraction failed: %w", &normReport)
				}
				// Merge any newly extracted literal variable values into op.Variables
				// so direct engine callers receive them in fetch.Input.
				if len(op.Document.Input.Variables) > 0 {
					if parsedVars, parseErr := astjson.ParseBytes(op.Document.Input.Variables); parseErr == nil && parsedVars != nil && parsedVars.Type() == astjson.TypeObject {
						existing := make(map[string]struct{}, len(op.Variables))
						for _, v := range op.Variables {
							existing[v.Name] = struct{}{}
						}
						parsedVars.GetObject().Visit(func(key []byte, v *astjson.Value) {
							k := string(key)
							if _, ok := existing[k]; !ok {
								op.Variables = append(op.Variables, resolve.SubgraphVariable{
									Name:  k,
									Value: v.MarshalTo(nil),
								})
							}
						})
					}
				}
				return grpcdatasource.NewDataSource(rpcTransport, grpcdatasource.DataSourceConfig{
					Operation:                op.Document,
					Definition:               upstreamSchemaAst,
					Mapping:                  grpcCfg.Mapping,
					Compiler:                 grpcCfg.Compiler,
					Disabled:                 grpcCfg.Disabled,
					UseProtoReflect:          grpcCfg.UseProtoReflect,
					FederationConfigs:        fedConfigs,
					SubgraphName:             subgraphName,
					FieldConditions:          op.FieldConditions,
					InlineFragmentConditions: op.InlineFragmentConditions,
					IsConditional:            op.IsConditional,
				})
			}
		} else {
			var err error

			opDocument, opReport := astparser.ParseGraphqlDocumentBytes(operation)
			if opReport.HasErrors() {
				p.stopWithError(errors.WithStack(fmt.Errorf("failed to parse operation: %w", &opReport)))
				return resolve.FetchConfiguration{}
			}

			dataSource, err = grpcdatasource.NewDataSource(p.rpcTransport, grpcdatasource.DataSourceConfig{
				Operation:         &opDocument,
				Definition:        p.config.schemaConfiguration.upstreamSchemaAst,
				Mapping:           p.config.grpc.Mapping,
				Compiler:          p.config.grpc.Compiler,
				Disabled:          p.config.grpc.Disabled,
				UseProtoReflect:   p.config.grpc.UseProtoReflect,
				FederationConfigs: p.dataSourcePlannerConfig.RequiredFields,
				// TODO: remove fallback logic in visitor for subgraph name and
				// add proper error handling if the subgraph name is not set in the mapping
				SubgraphName: p.dataSourceConfig.Name(),
			})
			if err != nil {
				p.stopWithError(errors.WithStack(fmt.Errorf("failed to create datasource: %w", err)))
				return resolve.FetchConfiguration{}
			}
		}
	}

	var entityReuse *resolve.EntityReusePlan
	if p.dataSourcePlannerConfig.Options.EnableEntityReuse && p.config.IsFederationEnabled() {
		// Template arguments in the envelope can depend on the fetch location.
		static := func(s string) bool { return !strings.Contains(s, "{{") && !strings.Contains(s, "$$") }
		if static(fetchMethod) && static(fetchURL) && static(string(header)) {
			entityReuse = p.entityReusePlan()
		}
	}

	objects := responseObjects(p.upstreamOperation)
	var subgraphOperation *resolve.SubgraphOperation
	if deferInput || deferGRPC {
		// Record only the header bytes that are actually printed into the
		// envelope today: omit when empty or JSON null (mirrors the guard in
		// httpclient.AssembleGraphQLRequestInput).
		var envelopeHeader []byte
		if len(header) != 0 && !bytes.Equal(header, literal.NULL) {
			envelopeHeader = header
		}
		subgraphOperation = &resolve.SubgraphOperation{
			Document:  p.upstreamOperation,
			Variables: p.upstreamVariablesList,
			Envelope: resolve.SubgraphRequestEnvelope{
				Method: fetchMethod,
				URL:    fetchURL,
				Header: envelopeHeader,
			},
			FieldConditions:          p.fieldConditions,
			InlineFragmentConditions: p.inlineFragmentConditions,
			OperationConditionID:     p.visitor.FetchCondition(p.id),
			IsConditional:            p.hasConditionalSelections,
			GRPCCompile:              grpcCompile,
		}
		// Seed the print cache with the compact operation bytes printOperation
		// already produced (preserving minification), so the renderSubgraphInputs
		// stage and dedupe reuse them verbatim instead of re-printing.
		if !p.hasConditionalSelections && !deferGRPC {
			subgraphOperation.SetPrintedQuery(operation)
		}
		p.upstreamOperation = nil
	}

	fc := resolve.FetchConfiguration{
		Input:                                 string(input),
		DataSource:                            dataSource,
		Variables:                             p.variables,
		RequiresEntityFetch:                   requiresEntityFetch,
		RequiresEntityBatchFetch:              requiresEntityBatchFetch,
		PostProcessing:                        postProcessing,
		SetTemplateOutputToNullOnVariableNull: requiresEntityFetch || requiresEntityBatchFetch,
		QueryPlan:                             p.queryPlan,
		OperationName:                         p.propagatedOperationName,
		SubgraphOperation:                     subgraphOperation,
	}
	fc.SetEntityReuse(entityReuse)
	fc.SetResponseObjects(objects)
	return fc
}

func (p *Planner[T]) shouldSelectSingleEntity() bool {
	return p.dataSourcePlannerConfig.HasRequiredFields() &&
		p.dataSourcePlannerConfig.PathType == plan.PlannerPathObject
}

func (p *Planner[T]) requiresEntityFetch() bool {
	return p.hasFederationRoot && p.dataSourcePlannerConfig.HasRequiredFields() && p.dataSourcePlannerConfig.PathType == plan.PlannerPathObject
}

func (p *Planner[T]) requiresEntityBatchFetch() bool {
	return p.hasFederationRoot && p.dataSourcePlannerConfig.HasRequiredFields() && p.dataSourcePlannerConfig.PathType != plan.PlannerPathObject
}

func (p *Planner[T]) ConfigureSubscription() plan.SubscriptionConfiguration {
	if p.config.subscription == nil {
		p.stopWithError(errors.WithStack(errors.New("ConfigureSubscription: subscription configuration is empty")))
		return plan.SubscriptionConfiguration{}
	}

	input, _ := p.createInputForQuery()

	input = httpclient.SetInputURL(input, []byte(p.config.subscription.URL))
	if p.config.subscription.UseSSE {
		input = httpclient.SetInputFlag(input, httpclient.USE_SSE)
		if p.config.subscription.SSEMethodPost {
			input = httpclient.SetInputFlag(input, httpclient.SSE_METHOD_POST)
		}
	}
	input = httpclient.SetInputWSSubprotocol(input, []byte(p.config.subscription.WsSubProtocol))

	header, err := json.Marshal(p.config.subscription.Header)
	if err != nil {
		p.stopWithError(errors.WithStack(fmt.Errorf("ConfigureSubscription: failed to marshal header: %w", err)))
		return plan.SubscriptionConfiguration{}
	}
	if len(header) != 0 && !bytes.Equal(header, literal.NULL) {
		input = httpclient.SetInputHeader(input, header)
	}

	if len(p.config.subscription.ForwardedClientHeaderNames) > 0 {
		headers, err := json.Marshal(p.config.subscription.ForwardedClientHeaderNames)
		if err != nil {
			p.stopWithError(errors.WithStack(fmt.Errorf("ConfigureSubscription: failed to marshal forwarded client header names: %w", err)))
			return plan.SubscriptionConfiguration{}
		}
		input = httpclient.SetForwardedClientHeaderNames(input, headers)
	}

	if len(p.config.subscription.ForwardedClientHeaderRegularExpressions) > 0 {
		headers, err := json.Marshal(p.config.subscription.ForwardedClientHeaderRegularExpressions)
		if err != nil {
			p.stopWithError(errors.WithStack(fmt.Errorf("ConfigureSubscription: failed to marshal forwarded client header regular expressions: %w", err)))
			return plan.SubscriptionConfiguration{}
		}
		input = httpclient.SetForwardedClientHeaderRegularExpressions(input, headers)
	}

	var subTpl *resolve.SubgraphQueryTemplate
	if p.dataSourcePlannerConfig.Options.EnableConditionalPlanning && (len(p.fieldConditions) > 0 || len(p.inlineFragmentConditions) > 0) && p.upstreamOperation != nil {
		subOp := &resolve.SubgraphOperation{
			Document:                 p.upstreamOperation,
			Variables:                p.upstreamVariablesList,
			FieldConditions:          p.fieldConditions,
			InlineFragmentConditions: p.inlineFragmentConditions,
			IsConditional:            true,
		}
		compiled, tplErr := resolve.CompileSubgraphQueryTemplate(subOp, p.variables, "", "")
		if tplErr != nil {
			p.stopWithError(errors.WithStack(fmt.Errorf("ConfigureSubscription: failed to compile conditional template: %w", tplErr)))
			return plan.SubscriptionConfiguration{}
		}
		subTpl = compiled
	}

	return plan.SubscriptionConfiguration{
		Input: string(input),
		DataSource: &SubscriptionSource{
			client:                 p.subscriptionClient,
			subscriptionOnStartFns: p.config.subscription.StartupHooks,
		},
		Variables:      p.variables,
		PostProcessing: DefaultPostProcessingConfiguration,
		QueryPlan:      p.queryPlan,
		QueryTemplate:  subTpl,
	}
}

func sanitize(element string) string {
	// replace all invalid characters with underscore
	return strings.Map(func(r rune) rune {
		if !unicode.IsDigit(r) && !unicode.IsLetter(r) && r != '_' {
			return '_'
		}
		return r
	}, element)
}

func sanitizeKey(element string) string {
	if element == "" {
		return ""
	}

	sanitized := sanitize(element)

	// remove consecutive underscores and leave only one
	builder := strings.Builder{}
	var prev rune

	for _, r := range sanitized {
		if r == '_' && prev == '_' {
			continue
		}

		builder.WriteRune(r)
		prev = r
	}

	return builder.String()
}

// buildUpstreamOperationName builds the name of the upstream operation.
// An operation name can only contain characters, digits and underscores. All other characters are replaced with underscores.
// As the subgraph name can contain special characters we need to make sure to sanitize it.
func (p *Planner[T]) buildUpstreamOperationName(ref int) string {
	operationName := p.visitor.Operation.OperationDefinitionNameBytes(ref).String()
	if operationName == "" {
		return ""
	}

	builder := strings.Builder{}
	operationName = strings.Trim(operationName, "_")

	subgraphName := sanitizeKey(p.dataSourceConfig.Name())
	subgraphName = strings.Trim(subgraphName, "_")

	builder.Grow(len(operationName) + len(subgraphName) + 2) // 2 is for delimiters "__"
	builder.WriteString(operationName + "__" + subgraphName)

	return builder.String()
}

func (p *Planner[T]) EnterOperationDefinition(ref int) {
	operationType := p.visitor.Operation.OperationDefinitions[ref].OperationType
	if p.dataSourcePlannerConfig.IsNested {
		operationType = ast.OperationTypeQuery
	}

	definition := p.upstreamOperation.AddOperationDefinitionToRootNodes(ast.OperationDefinition{
		OperationType: operationType,
	})

	if p.dataSourcePlannerConfig.Options.EnableOperationNamePropagation {
		operation := p.buildUpstreamOperationName(ref)
		p.propagatedOperationName = operation
		if operation != "" {
			p.upstreamOperation.OperationDefinitions[definition.Ref].Name = p.upstreamOperation.Input.AppendInputString(operation)
		}
	}

	p.nodes = append(p.nodes, definition)
}

func (p *Planner[T]) LeaveOperationDefinition(_ int) {
	p.nodes = p.nodes[:len(p.nodes)-1]
}

func (p *Planner[T]) EnterSelectionSet(ref int) {
	p.debugPrintOperationOnEnter(ast.NodeKindSelectionSet, ref)

	p.parentTypeNodes = append(p.parentTypeNodes, p.visitor.Walker.EnclosingTypeDefinition)
	if p.insideCustomScalarField {
		return
	}

	p.selectionSetDepths = append(p.selectionSetDepths, len(p.nodes))

	parent := p.nodes[len(p.nodes)-1]
	set := p.upstreamOperation.AddSelectionSet()
	switch parent.Kind {
	case ast.NodeKindSelectionSet:
		// this happens when we're inside the root of a nested abstract federated query
		// we want to walk into and out of the selection set because the root field is abstract
		// this allows us to walk out of the inline fragment in the root
		// however, as a nested operation always starts with an Operation Definition and a Selection Set
		// we don't want to add the selection set to the root nodes
		return
	case ast.NodeKindOperationDefinition:
		p.upstreamOperation.OperationDefinitions[parent.Ref].HasSelections = true
		p.upstreamOperation.OperationDefinitions[parent.Ref].SelectionSet = set.Ref
	case ast.NodeKindField:
		p.upstreamOperation.Fields[parent.Ref].HasSelections = true
		p.upstreamOperation.Fields[parent.Ref].SelectionSet = set.Ref
	case ast.NodeKindInlineFragment:
		p.upstreamOperation.InlineFragments[parent.Ref].HasSelections = true
		p.upstreamOperation.InlineFragments[parent.Ref].SelectionSet = set.Ref
		if p.hasFederationRoot && p.isEntitiesSelectionSet(p.nodes[:len(p.nodes)-1]) {
			p.nodes = append(p.nodes, set)
			// An interface object would answer with the interface name and overwrite the concrete type that is already known.
			if !p.isInterfaceObject(p.upstreamOperation.InlineFragmentTypeConditionNameString(parent.Ref)) {
				p.addTypenameToSelectionSet(set.Ref)
			}
			return
		}
	}
	p.nodes = append(p.nodes, set)

	if parent.Kind == ast.NodeKindOperationDefinition {
		p.addRepresentationsQuery()
	}

	// abstract values are validated against the contract by their runtime type,
	// so the upstream must always report it. This also covers the InterfaceObject
	// case, which needs __typename for an initial typename value.
	switch p.visitor.Walker.EnclosingTypeDefinition.Kind {
	case ast.NodeKindInterfaceTypeDefinition, ast.NodeKindUnionTypeDefinition:
		p.addTypenameToSelectionSet(set.Ref)
	}
}

func (p *Planner[T]) addTypenameToSelectionSet(selectionSet int) {
	field := p.upstreamOperation.AddField(ast.Field{
		Name: p.upstreamOperation.Input.AppendInputString("__typename"),
	})
	p.upstreamOperation.AddSelection(selectionSet, ast.Selection{
		Ref:  field.Ref,
		Kind: ast.SelectionKindField,
	})
}

func (p *Planner[T]) LeaveSelectionSet(ref int) {
	p.debugPrintOperationOnLeave(ast.NodeKindSelectionSet, ref)

	p.parentTypeNodes = p.parentTypeNodes[:len(p.parentTypeNodes)-1]
	if p.insideCustomScalarField {
		return
	}

	// Not every selection set adds a node, and the fields of an entity add one that they don't remove.
	last := len(p.selectionSetDepths) - 1
	p.nodes = p.nodes[:p.selectionSetDepths[last]]
	p.selectionSetDepths = p.selectionSetDepths[:last]
}

func (p *Planner[T]) EnterInlineFragment(ref int) {
	p.debugPrintOperationOnEnter(ast.NodeKindInlineFragment, ref)

	if p.insideCustomScalarField {
		return
	}

	if p.config.IsFederationEnabled() && !p.hasFederationRoot && p.isNestedRequest() {
		// if we're inside the nested root of a federated abstract query,
		// we're walking into the inline fragment as the root
		// however, as we're already handling the inline fragment when we walk into the root field,
		// we can skip this one
		return
	}

	hasTypeCondition := p.visitor.Operation.InlineFragmentHasTypeCondition(ref)
	// after normalization the type condition is always present
	IsOfTheSameType := p.visitor.Operation.InlineFragmentIsOfTheSameType(ref)

	// create inline fragment and selection
	inlineFragmentRef := p.upstreamOperation.AddInlineFragment(ast.InlineFragment{
		TypeCondition: ast.TypeCondition{
			Type: ast.InvalidRef,
		},
	})

	currentSelectionSet := p.nodes[len(p.nodes)-1].Ref

	// _entities returns the _Entity union, so a fragment on it always needs a type condition
	isInEntities := p.hasFederationRoot && p.isInEntitiesSelectionSet()

	// when fragment has type condition, and it is not of the same type
	// we need to add __typename field to selection set
	if isInEntities || (hasTypeCondition && !IsOfTheSameType) {
		typeCondition := p.visitor.Walker.EnclosingTypeDefinition.NameBytes(p.visitor.Definition)
		if hasTypeCondition {
			typeCondition = p.visitor.Operation.InlineFragmentTypeConditionName(ref)
		}

		onTypeName := p.visitor.Config.Types.RenameTypeNameOnMatchBytes(typeCondition)

		// rename type name in case it is required by entity interface
		shouldRenameInterfaceObjectType, newName := p.interfaceObjectTypeShouldBeRenamed(string(onTypeName))
		if shouldRenameInterfaceObjectType {
			onTypeName = []byte(newName)
		}

		if bytes.Equal(typeCondition, p.visitor.Definition.Index.QueryTypeName) {
			// the subgraph can have another name for its query type, e.g. schema { query: Queries }
			schema, err := p.config.UpstreamSchema()
			if err != nil {
				p.stopWithError(errors.WithStack(fmt.Errorf("EnterInlineFragment: failed to read upstream schema: %w", err)))
				return
			}
			onTypeName = schema.Index.QueryTypeName
		}

		fragmentTypeRef := p.upstreamOperation.AddNamedType(onTypeName)

		p.upstreamOperation.InlineFragments[inlineFragmentRef].TypeCondition.Type = fragmentTypeRef

		if !shouldRenameInterfaceObjectType && !isInEntities {
			// add __typename field to selection set which contains typeCondition
			// so that the resolver can distinguish between the response types
			p.addTypenameToSelectionSet(currentSelectionSet)
		}
	}

	selection := ast.Selection{
		Kind: ast.SelectionKindInlineFragment,
		Ref:  inlineFragmentRef,
	}
	p.upstreamOperation.AddSelection(currentSelectionSet, selection)

	inlineFragmentNode := ast.Node{Kind: ast.NodeKindInlineFragment, Ref: inlineFragmentRef}
	p.nodes = append(p.nodes, inlineFragmentNode)

	if p.dataSourcePlannerConfig.Options.EnableConditionalPlanning {
		fragCond := p.visitor.FragmentExecutionCondition(ref)
		if p.inlineFragmentConditions == nil {
			p.inlineFragmentConditions = make(map[int]resolve.SubgraphNodeCondition)
		}
		p.inlineFragmentConditions[inlineFragmentRef] = resolve.SubgraphNodeCondition{
			ConditionID: fragCond,
		}
		if fragCond != resolve.ConditionAlwaysTrue {
			p.hasConditionalSelections = true
		}
	}
}

func (p *Planner[T]) LeaveInlineFragment(ref int) {
	p.debugPrintOperationOnLeave(ast.NodeKindInlineFragment, ref)

	if p.insideCustomScalarField {
		return
	}

	lastIndex := len(p.nodes) - 1
	if p.nodes[lastIndex].Kind == ast.NodeKindInlineFragment {
		p.nodes = p.nodes[:lastIndex]
	}
}

func (p *Planner[T]) EnterField(ref int) {
	p.debugPrintOperationOnEnter(ast.NodeKindField, ref)

	p.lastFieldEnclosingTypeName = p.visitor.Walker.EnclosingTypeDefinition.NameString(p.visitor.Definition)

	if !p.allowField(ref) {
		return
	}

	if p.insideCustomScalarField {
		return
	}

	fieldName := p.visitor.Operation.FieldNameString(ref)

	typeName := p.lastFieldEnclosingTypeName
	if shouldRenameInterfaceObjectType, newTypeName := p.interfaceObjectTypeShouldBeRenamed(typeName); shouldRenameInterfaceObjectType {
		typeName = newTypeName
	}

	fieldConfiguration := p.visitor.Config.Fields.ForTypeField(typeName, fieldName)

	for i := range p.config.customScalarTypeFields {
		if p.config.customScalarTypeFields[i].TypeName == typeName && p.config.customScalarTypeFields[i].FieldName == fieldName {
			p.insideCustomScalarField = true
			p.customScalarFieldRef = ref
			p.addFieldArguments(p.addCustomField(ref), ref, fieldConfiguration)
			return
		}
	}

	// store root field name and ref
	if p.rootFieldName == "" {
		p.rootFieldName = fieldName
		p.rootFieldRef = ref
	}
	// store root type name
	if p.rootTypeName == "" {
		p.rootTypeName = p.lastFieldEnclosingTypeName
	}

	p.handleOnTypeInlineFragment()

	p.addFieldArguments(p.addField(ref), ref, fieldConfiguration)
}

func (p *Planner[T]) addFieldArguments(upstreamFieldRef int, fieldRef int, fieldConfiguration *plan.FieldConfiguration) {
	if fieldConfiguration != nil {
		for i := range fieldConfiguration.Arguments {
			argumentConfiguration := fieldConfiguration.Arguments[i]
			p.configureArgument(upstreamFieldRef, fieldRef, *fieldConfiguration, argumentConfiguration)
		}
	}
}

func (p *Planner[T]) addCustomField(ref int) (upstreamFieldRef int) {
	fieldName, alias := p.handleFieldAlias(ref)
	fieldNode := p.upstreamOperation.AddField(ast.Field{
		Name:  p.upstreamOperation.Input.AppendInputString(fieldName),
		Alias: alias,
	})
	selection := ast.Selection{
		Kind: ast.SelectionKindField,
		Ref:  fieldNode.Ref,
	}
	p.upstreamOperation.AddSelection(p.nodes[len(p.nodes)-1].Ref, selection)
	p.recordUpstreamFieldCondition(ref, fieldNode.Ref)
	return fieldNode.Ref
}

func (p *Planner[T]) recordUpstreamFieldCondition(downstreamFieldRef, upstreamFieldRef int) {
	if !p.dataSourcePlannerConfig.Options.EnableConditionalPlanning {
		return
	}
	if p.visitor.IsRepeatedField(p.id, downstreamFieldRef) {
		if p.repeatedFields == nil {
			p.repeatedFields = make(map[int]struct{})
		}
		p.repeatedFields[upstreamFieldRef] = struct{}{}
	}
	execCond := p.visitor.FieldExecutionCondition(downstreamFieldRef)
	deferScope, hasDeferScope := p.visitor.FieldDeferScope(downstreamFieldRef)
	if p.fieldConditions == nil {
		p.fieldConditions = make(map[int]resolve.SubgraphNodeCondition)
	}
	p.fieldConditions[upstreamFieldRef] = resolve.SubgraphNodeCondition{
		ConditionID:   execCond,
		DeferScope:    deferScope,
		HasDeferScope: hasDeferScope,
	}
	if execCond != resolve.ConditionAlwaysTrue || hasDeferScope {
		p.hasConditionalSelections = true
	}
}

func (p *Planner[T]) LeaveField(ref int) {
	p.debugPrintOperationOnLeave(ast.NodeKindField, ref)

	if !p.allowField(ref) {
		return
	}

	if p.insideCustomScalarField {
		if p.customScalarFieldRef == ref {
			p.insideCustomScalarField = false
			p.customScalarFieldRef = 0
		}
		return
	}

	p.nodes = p.nodes[:len(p.nodes)-1]
}

// allowField - allows processing a field if datasource has corresponding root or child node
// This check is required cause planner will add parent path as well, but we not always need to add fields from path.
// This is 3rd step of checks in addition to: planning path and skipFor functionality
// if field is __typename, it is always allowed
func (p *Planner[T]) allowField(ref int) bool {
	fieldAliasOrName := p.visitor.Operation.FieldAliasOrNameString(ref)

	// In addition, we skip field if its path are equal to planner parent path
	// This is required to correctly plan on datasource which has corresponding child/root node,
	// but we don't need to add it to the query as we are in the nested request
	currentPath := fmt.Sprintf("%s.%s", p.visitor.Walker.Path.DotDelimitedString(), fieldAliasOrName)
	if p.dataSourcePlannerConfig.ParentPath != "query" && p.dataSourcePlannerConfig.ParentPath == currentPath {
		p.DebugPrint("allowField: false path:", currentPath, "is equal to parent path", p.dataSourcePlannerConfig.ParentPath)
		return false
	}

	return true
}

func (p *Planner[T]) EnterArgument(_ int) {
	if p.insideCustomScalarField {
		return
	}
}

func (p *Planner[T]) EnterDocument(_, _ *ast.Document) {
	if p.upstreamOperation == nil {
		p.upstreamOperation = ast.NewSmallDocument()
	} else {
		p.upstreamOperation.Reset()
	}
	p.nodes = p.nodes[:0]
	p.selectionSetDepths = p.selectionSetDepths[:0]
	p.parentTypeNodes = p.parentTypeNodes[:0]
	p.upstreamVariables = nil
	p.upstreamVariablesList = nil
	p.recordUpstreamVariables = (p.dataSourcePlannerConfig.Options.EnableMultiFetch || p.dataSourcePlannerConfig.Options.EnableConditionalPlanning) && p.config.grpc == nil
	p.representationsVariableNameCached = ""
	p.fieldConditions = nil
	p.inlineFragmentConditions = nil
	p.repeatedFields = nil
	p.hasConditionalSelections = false
	p.variables = p.variables[:0]
	p.hasFederationRoot = false
	p.hasFieldRename = false
	p.queryPlan = nil
	p.propagatedOperationName = ""

	// reset information about root type
	p.rootTypeName = ""
	p.rootFieldName = ""
	p.rootFieldRef = -1

	// reset info about arg type
	p.argTypeRef = -1

	p.addDirectivesToVariableDefinitions = map[int][]int{}
	p.addedInlineFragments = map[onTypeInlineFragment]struct{}{}
}

func (p *Planner[T]) LeaveDocument(_, _ *ast.Document) {
	p.addRepresentationsVariable()
}

// representationsVariableName returns a collision-free name for the synthetic
// representations variable.
func (p *Planner[T]) representationsVariableName() string {
	if p.representationsVariableNameCached != "" {
		return p.representationsVariableNameCached
	}
	name := "representations"
	if p.downstreamDeclaresVariable(name) {
		candidate := "_representations"
		for i := 2; p.downstreamDeclaresVariable(candidate); i++ {
			candidate = fmt.Sprintf("_representations%d", i)
		}
		name = candidate
	}
	p.representationsVariableNameCached = name
	return name
}

// downstreamDeclaresVariable reports whether the downstream document declares
// a variable with the given name.
func (p *Planner[T]) downstreamDeclaresVariable(name string) bool {
	if p.visitor == nil || p.visitor.Operation == nil {
		return false
	}
	nameBytes := []byte(name)
	for ref := range p.visitor.Operation.VariableDefinitions {
		if bytes.Equal(p.visitor.Operation.VariableDefinitionNameBytes(ref), nameBytes) {
			return true
		}
	}
	return false
}

func (p *Planner[T]) addRepresentationsVariable() {
	if !p.hasFederationRoot {
		return
	}

	if !p.dataSourcePlannerConfig.HasRequiredFields() {
		return
	}

	variable, _ := p.variables.AddVariable(p.buildRepresentationsVariable())

	p.upstreamVariables, _ = p.setUpstreamVariable(p.upstreamVariables, p.representationsVariableName(), fmt.Appendf(nil, "[%s]", variable))
}

func (p *Planner[T]) buildRepresentationsVariable() resolve.Variable {
	objects := make([]*resolve.Object, 0, len(p.dataSourcePlannerConfig.RequiredFields))
	for _, cfg := range p.dataSourcePlannerConfig.RequiredFields {
		node, err := buildRepresentationVariableNode(p.visitor.Definition, cfg, p.dataSourceConfig.FederationConfiguration())
		if err != nil {
			p.stopWithError(errors.WithStack(fmt.Errorf("buildRepresentationsVariable: failed to build representation variable node: %w", err)))
			return nil
		}

		objects = append(objects, node)
	}

	return resolve.NewResolvableObjectVariable(
		mergeRepresentationVariableNodes(objects),
	)
}

func (p *Planner[T]) addRepresentationsQuery() {
	isNestedFederationRequest := p.dataSourcePlannerConfig.IsNested && p.config.IsFederationEnabled() && p.dataSourcePlannerConfig.HasRequiredFields()

	if !isNestedFederationRequest {
		return
	}

	p.hasFederationRoot = true
	// query($representations: [_Any!]!){_entities(representations: $representations){... on Product
	p.addRepresentationsVariableDefinition() // $representations: [_Any!]!
	p.addEntitiesSelectionSet()              // {_entities(representations: $representations)
}

func (p *Planner[T]) handleOnTypeInlineFragment() {
	if p.hasFederationRoot {
		if !p.isInEntitiesSelectionSet() {
			// if we querying field of entity type, but we are not in the root of the query
			// we should not add representations variable and should not add inline fragment
			// e.g. query { _entities { ... on Product { price info {name} } } }
			// where Info is an entity type, but it is used as a field of Product
			//
			// At the same time, we may need to update representations variables, but not to add an inline fragment
			// cause, we could have a field which requires an additional field from entity type, which is not a key
			return
		}

		// add inline fragment again, because it could be another entity type
		// e.g. parallel request for a few entities
		// ... on Product { price }
		// ,,, on StockItem { stock }
		if !p.isOnTypeInlineFragmentAllowed() {
			return
		}
		p.addOnTypeInlineFragment() // ... on Product
		return
	}
}

func (p *Planner[T]) fieldDefinition(fieldName, typeName string) *ast.FieldDefinition {
	node, ok := p.visitor.Definition.Index.FirstNodeByNameStr(typeName)
	if !ok {
		return nil
	}
	definition, ok := p.visitor.Definition.NodeFieldDefinitionByName(node, []byte(fieldName))
	if !ok {
		return nil
	}
	return &p.visitor.Definition.FieldDefinitions[definition]
}

// isOnTypeInlineFragmentAllowed returns false if we already have an entity fragment with the same type name
func (p *Planner[T]) isOnTypeInlineFragmentAllowed() bool {
	p.DebugPrint("isOnTypeInlineFragmentAllowed")

	if len(p.nodes) <= 1 || p.nodes[len(p.nodes)-1].Kind != ast.NodeKindSelectionSet {
		return true
	}

	fragmentInfo := onTypeInlineFragment{
		TypeCondition: p.lastFieldEnclosingTypeName,
		SelectionSet:  p.nodes[len(p.nodes)-1].Ref,
	}

	_, exists := p.addedInlineFragments[fragmentInfo]
	return !exists
}

func (p *Planner[T]) isInEntitiesSelectionSet() bool {
	return p.isEntitiesSelectionSet(p.nodes)
}

// isEntitiesSelectionSet reports whether the last of the nodes is the selection set of the _entities field.
func (p *Planner[T]) isEntitiesSelectionSet(nodes []ast.Node) bool {
	if len(nodes) <= 2 {
		return false
	}

	if nodes[len(nodes)-1].Kind != ast.NodeKindSelectionSet {
		return false
	}

	if nodes[len(nodes)-2].Kind != ast.NodeKindField {
		return false
	}

	fieldName := p.upstreamOperation.FieldNameBytes(nodes[len(nodes)-2].Ref)

	return bytes.Equal(fieldName, []byte("_entities"))
}

func (p *Planner[T]) interfaceObjectTypeShouldBeRenamed(typeName string) (ok bool, newName string) {
	for _, interfaceObjectCfg := range p.dataSourceConfig.FederationConfiguration().InterfaceObjects {
		if slices.Contains(interfaceObjectCfg.ConcreteTypeNames, typeName) {
			return true, interfaceObjectCfg.InterfaceTypeName
		}
	}
	return false, ""
}

// isInterfaceObject reports whether the subgraph knows only the interface name of the type, so its __typename is never the concrete one.
func (p *Planner[T]) isInterfaceObject(typeName string) bool {
	return slices.ContainsFunc(p.dataSourceConfig.FederationConfiguration().InterfaceObjects, func(configuration plan.EntityInterfaceConfiguration) bool {
		return configuration.InterfaceTypeName == typeName
	})
}

func (p *Planner[T]) addOnTypeInlineFragment() {
	p.DebugPrint("addOnTypeInlineFragment")

	shouldCopyDirectives := false
	copyFromRef := ast.InvalidRef
	if len(p.visitor.Walker.Ancestors) > 2 &&
		p.visitor.Walker.Ancestors[len(p.visitor.Walker.Ancestors)-2].Kind == ast.NodeKindInlineFragment &&
		p.visitor.Operation.InlineFragmentHasDirectives(p.visitor.Walker.Ancestors[len(p.visitor.Walker.Ancestors)-2].Ref) {
		shouldCopyDirectives = true
		copyFromRef = p.visitor.Walker.Ancestors[len(p.visitor.Walker.Ancestors)-2].Ref

		// TODO: check whole ancestor tree for the inline fragment with directives
	}

	selectionSet := p.upstreamOperation.AddSelectionSet()
	onTypeName := p.visitor.Config.Types.RenameTypeNameOnMatchBytes([]byte(p.lastFieldEnclosingTypeName))

	// rename type name in case it is required by entity interface
	shouldRenameInterfaceObjectType, newName := p.interfaceObjectTypeShouldBeRenamed(p.lastFieldEnclosingTypeName)
	if shouldRenameInterfaceObjectType {
		onTypeName = []byte(newName)
	}

	// we should not request a typename when we jump to an interface object
	if !p.isInterfaceObject(string(onTypeName)) {
		// NOTE: we are adding __typename field to the selection set of the inline fragment,
		// not the parent selection set, as it turns out that some subgraph implementations
		// could not handle __typename field in the _entities selection set
		p.addTypenameToSelectionSet(selectionSet.Ref)
	}

	typeRef := p.upstreamOperation.AddNamedType(onTypeName)
	inlineFragment := p.upstreamOperation.AddInlineFragment(ast.InlineFragment{
		HasSelections: true,
		SelectionSet:  selectionSet.Ref,
		TypeCondition: ast.TypeCondition{
			Type: typeRef,
		},
	})

	if shouldCopyDirectives {
		for _, ref := range p.visitor.Operation.InlineFragments[copyFromRef].Directives.Refs {
			p.addDirectiveToNode(ref, ast.Node{Kind: ast.NodeKindInlineFragment, Ref: inlineFragment})
		}
	}

	p.upstreamOperation.AddSelection(p.nodes[len(p.nodes)-1].Ref, ast.Selection{
		Kind: ast.SelectionKindInlineFragment,
		Ref:  inlineFragment,
	})
	p.nodes = append(p.nodes, selectionSet)

	fragmentInfo := onTypeInlineFragment{
		SelectionSet:  selectionSet.Ref,
		TypeCondition: string(onTypeName),
	}
	p.addedInlineFragments[fragmentInfo] = struct{}{}
}

func (p *Planner[T]) addEntitiesSelectionSet() {
	// The _entities argument name is fixed by the federation schema
	// (_entities(representations: ...)); only the variable it binds to is
	// renamed when the client already declares a $representations variable.
	argumentLiteral := p.upstreamOperation.Input.AppendInputString("representations")
	variableLiteral := p.upstreamOperation.Input.AppendInputString(p.representationsVariableName())
	representationsVariable := p.upstreamOperation.AddVariableValue(ast.VariableValue{
		Name: variableLiteral,
	})
	representationsArgument := p.upstreamOperation.AddArgument(ast.Argument{
		Name: argumentLiteral,
		Value: ast.Value{
			Kind: ast.ValueKindVariable,
			Ref:  representationsVariable,
		},
	})

	// _entities
	entitiesSelectionSet := p.upstreamOperation.AddSelectionSet()
	entitiesField := p.upstreamOperation.AddField(ast.Field{
		Name:          p.upstreamOperation.Input.AppendInputString("_entities"),
		HasSelections: true,
		HasArguments:  true,
		Arguments: ast.ArgumentList{
			Refs: []int{representationsArgument},
		},
		SelectionSet: entitiesSelectionSet.Ref,
	})
	p.upstreamOperation.AddSelection(p.nodes[len(p.nodes)-1].Ref, ast.Selection{
		Kind: ast.SelectionKindField,
		Ref:  entitiesField.Ref,
	})
	p.nodes = append(p.nodes, entitiesField, entitiesSelectionSet)
}

func (p *Planner[T]) addRepresentationsVariableDefinition() {
	anyType := p.upstreamOperation.AddNamedType([]byte("_Any"))
	nonNullAnyType := p.upstreamOperation.AddNonNullType(anyType)
	listOfNonNullAnyType := p.upstreamOperation.AddListType(nonNullAnyType)
	nonNullListOfNonNullAnyType := p.upstreamOperation.AddNonNullType(listOfNonNullAnyType)

	representationsVariable := p.upstreamOperation.ImportVariableValue([]byte(p.representationsVariableName()))
	p.upstreamOperation.AddVariableDefinitionToOperationDefinition(p.nodes[0].Ref, representationsVariable, nonNullListOfNonNullAnyType)
}

func (p *Planner[T]) isNestedRequest() bool {
	for i := range p.nodes {
		if p.nodes[i].Kind == ast.NodeKindField {
			return false
		}
	}
	selectionSetAncestors := 0
	for i := range p.visitor.Walker.Ancestors {
		if p.visitor.Walker.Ancestors[i].Kind == ast.NodeKindSelectionSet {
			selectionSetAncestors++
			if selectionSetAncestors == 2 {
				return true
			}
		}
	}
	return false
}

func (p *Planner[T]) storeArgType(typeName, fieldName, argName string) {
	typeNode, _ := p.visitor.Definition.Index.FirstNodeByNameStr(typeName)

	for _, fieldDefRef := range p.visitor.Definition.ObjectTypeDefinitions[typeNode.Ref].FieldsDefinition.Refs {
		if bytes.Equal(p.visitor.Definition.FieldDefinitionNameBytes(fieldDefRef), []byte(fieldName)) {
			for _, argDefRef := range p.visitor.Definition.FieldDefinitions[fieldDefRef].ArgumentsDefinition.Refs {
				if bytes.Equal(p.visitor.Definition.InputValueDefinitionNameBytes(argDefRef), []byte(argName)) {
					p.argTypeRef = p.visitor.Definition.ResolveListOrNameType(p.visitor.Definition.InputValueDefinitions[argDefRef].Type)
					return
				}
			}
		}
	}
}

func (p *Planner[T]) configureArgument(upstreamFieldRef, downstreamFieldRef int, fieldConfig plan.FieldConfiguration, argumentConfiguration plan.ArgumentConfiguration) {
	p.storeArgType(fieldConfig.TypeName, fieldConfig.FieldName, argumentConfiguration.Name)

	switch argumentConfiguration.SourceType {
	case plan.FieldArgumentSource:
		p.configureFieldArgumentSource(upstreamFieldRef, downstreamFieldRef, argumentConfiguration)
	case plan.ObjectFieldSource:
		p.configureObjectFieldSource(upstreamFieldRef, downstreamFieldRef, fieldConfig, argumentConfiguration)
	}

	p.argTypeRef = -1
}

// configureFieldArgumentSource - creates variables for a plain argument types, in case object or list types goes deep and calls applyInlineFieldArgument
func (p *Planner[T]) configureFieldArgumentSource(upstreamFieldRef, downstreamFieldRef int, argumentConfiguration plan.ArgumentConfiguration) {
	fieldArgument, ok := p.visitor.Operation.FieldArgument(downstreamFieldRef, []byte(argumentConfiguration.Name))
	if !ok {
		return
	}
	value := p.visitor.Operation.ArgumentValue(fieldArgument)
	if value.Kind != ast.ValueKindVariable {
		p.applyInlineFieldArgument(upstreamFieldRef, downstreamFieldRef, argumentConfiguration.Name, argumentConfiguration.SourcePath)
		return
	}
	variableName := p.visitor.Operation.VariableValueNameBytes(value.Ref)
	variableNameStr := p.visitor.Operation.VariableValueNameString(value.Ref)

	contextVariable := &resolve.ContextVariable{
		Path:     []string{variableNameStr},
		Renderer: resolve.NewJSONVariableRenderer(),
	}

	contextVariableName, exists := p.variables.AddVariable(contextVariable)
	variableValueRef, argRef := p.upstreamOperation.AddVariableValueArgument([]byte(argumentConfiguration.Name), variableName) // add the argument to the field, but don't redefine it
	p.upstreamOperation.AddArgumentToField(upstreamFieldRef, argRef)

	if exists { // if the variable exists we don't have to put it onto the variables declaration again, skip
		return
	}

	for _, i := range p.visitor.Operation.OperationDefinitions[p.visitor.Walker.Ancestors[0].Ref].VariableDefinitions.Refs {
		ref := p.visitor.Operation.VariableDefinitions[i].VariableValue.Ref
		if !p.visitor.Operation.VariableValueNameBytes(ref).Equals(variableName) {
			continue
		}
		typeName := p.visitor.Operation.ResolveTypeNameString(p.visitor.Operation.VariableDefinitions[i].Type)
		typeName = p.visitor.Config.Types.RenameTypeNameOnMatchStr(typeName)
		if argumentConfiguration.RenameTypeTo != "" {
			typeName = argumentConfiguration.RenameTypeTo
		}
		importedType := p.visitor.Importer.ImportTypeWithRename(p.visitor.Operation.VariableDefinitions[i].Type, p.visitor.Operation, p.upstreamOperation, typeName)
		p.upstreamOperation.AddVariableDefinitionToOperationDefinition(p.nodes[0].Ref, variableValueRef, importedType)

		if add, ok := p.addDirectivesToVariableDefinitions[i]; ok {
			for _, directive := range add {
				p.addDirectiveToNode(directive, ast.Node{Kind: ast.NodeKindVariableDefinition, Ref: i})
			}
		}
	}

	p.upstreamVariables, _ = p.setUpstreamVariable(p.upstreamVariables, variableNameStr, []byte(contextVariableName))
}

// applyInlineFieldArgument - configures arguments for a complex argument of a list or input object type
func (p *Planner[T]) applyInlineFieldArgument(upstreamField, downstreamField int, argumentName string, sourcePath []string) {
	fieldArgument, ok := p.visitor.Operation.FieldArgument(downstreamField, []byte(argumentName))
	if !ok {
		return
	}
	value := p.visitor.Operation.ArgumentValue(fieldArgument)
	importedValue := p.visitor.Importer.ImportValue(value, p.visitor.Operation, p.upstreamOperation)
	argRef := p.upstreamOperation.AddArgument(ast.Argument{
		Name:  p.upstreamOperation.Input.AppendInputString(argumentName),
		Value: importedValue,
	})
	p.upstreamOperation.AddArgumentToField(upstreamField, argRef)

	p.addVariableDefinitionsRecursively(value, sourcePath, nil)
}

// resolveNestedArgumentType - extracts type of nested field or array element of argument
// fieldName - exists only for ast.ValueKindObject type of argument
func (p *Planner[T]) resolveNestedArgumentType(fieldName []byte) (fieldTypeRef int) {
	if fieldName == nil {
		return p.visitor.Definition.ResolveListOrNameType(p.argTypeRef)
	}

	argTypeName := p.visitor.Definition.ResolveTypeNameString(p.argTypeRef)
	argTypeNode, _ := p.visitor.Definition.Index.FirstNodeByNameStr(argTypeName)

	for _, inputFieldDefRef := range p.visitor.Definition.InputObjectTypeDefinitions[argTypeNode.Ref].InputFieldsDefinition.Refs {
		if bytes.Equal(p.visitor.Definition.InputValueDefinitionNameBytes(inputFieldDefRef), fieldName) {
			return p.visitor.Definition.InputValueDefinitions[inputFieldDefRef].Type
		}
	}

	return -1
}

// addVariableDefinitionsRecursively - recursively configures variables inside a list or an input type
func (p *Planner[T]) addVariableDefinitionsRecursively(value ast.Value, sourcePath []string, fieldName []byte) {
	switch value.Kind {
	case ast.ValueKindObject:
		prevArgTypeRef := p.argTypeRef
		p.argTypeRef = p.resolveNestedArgumentType(fieldName)
		for _, objectFieldRef := range p.visitor.Operation.ObjectValues[value.Ref].Refs {
			p.addVariableDefinitionsRecursively(p.visitor.Operation.ObjectFields[objectFieldRef].Value, sourcePath, p.visitor.Operation.ObjectFieldNameBytes(objectFieldRef))
		}
		p.argTypeRef = prevArgTypeRef
		return
	case ast.ValueKindList:
		for _, i := range p.visitor.Operation.ListValues[value.Ref].Refs {
			p.addVariableDefinitionsRecursively(p.visitor.Operation.Values[i], sourcePath, nil)
		}
		return
	case ast.ValueKindVariable:
		// continue after switch
	default:
		return
	}

	variableName := p.visitor.Operation.VariableValueNameBytes(value.Ref)
	variableNameStr := p.visitor.Operation.VariableValueNameString(value.Ref)
	variableDefinition, exists := p.visitor.Operation.VariableDefinitionByNameAndOperation(p.visitor.Walker.Ancestors[0].Ref, variableName)
	if !exists {
		return
	}

	variableDefinitionTypeRef := p.visitor.Operation.VariableDefinitions[variableDefinition].Type
	variableDefinitionTypeName := p.visitor.Operation.ResolveTypeNameString(variableDefinitionTypeRef)
	variableDefinitionTypeName = p.visitor.Config.Types.RenameTypeNameOnMatchStr(variableDefinitionTypeName)

	contextVariable := &resolve.ContextVariable{
		Path:     append(sourcePath, variableNameStr),
		Renderer: resolve.NewJSONVariableRenderer(),
	}
	contextVariableName, variableExists := p.variables.AddVariable(contextVariable)
	if variableExists {
		return
	}

	importedVariableDefinition := p.visitor.Importer.ImportVariableDefinitionWithRename(variableDefinition, p.visitor.Operation, p.upstreamOperation, variableDefinitionTypeName)
	p.upstreamOperation.AddImportedVariableDefinitionToOperationDefinition(p.nodes[0].Ref, importedVariableDefinition)

	p.upstreamVariables, _ = p.setUpstreamVariable(p.upstreamVariables, variableNameStr, []byte(contextVariableName))
}

// configureObjectFieldSource - configures source of a field when it has variables coming from current object
func (p *Planner[T]) configureObjectFieldSource(upstreamFieldRef, downstreamFieldRef int, fieldConfiguration plan.FieldConfiguration, argumentConfiguration plan.ArgumentConfiguration) {
	if len(argumentConfiguration.SourcePath) < 1 {
		return
	}

	fieldName := p.visitor.Operation.FieldNameUnsafeString(downstreamFieldRef)

	if len(fieldConfiguration.Path) == 1 {
		fieldName = fieldConfiguration.Path[0]
	}

	queryTypeDefinition, exists := p.visitor.Definition.Index.FirstNodeByNameBytes(p.visitor.Definition.Index.QueryTypeName)
	if !exists {
		return
	}
	argumentDefinition := p.visitor.Definition.NodeFieldDefinitionArgumentDefinitionByName(queryTypeDefinition, []byte(fieldName), []byte(argumentConfiguration.Name))
	if argumentDefinition == -1 {
		return
	}

	argumentType := p.visitor.Definition.InputValueDefinitionType(argumentDefinition)
	variableName := p.upstreamOperation.GenerateUnusedVariableDefinitionName(p.nodes[0].Ref)
	variableValue, argument := p.upstreamOperation.AddVariableValueArgument([]byte(argumentConfiguration.Name), variableName)
	p.upstreamOperation.AddArgumentToField(upstreamFieldRef, argument)

	typeName := p.visitor.Operation.ResolveTypeNameString(argumentType)
	typeName = p.visitor.Config.Types.RenameTypeNameOnMatchStr(typeName)
	if argumentConfiguration.RenameTypeTo != "" {
		typeName = argumentConfiguration.RenameTypeTo
	}

	importedType := p.visitor.Importer.ImportTypeWithRename(argumentType, p.visitor.Definition, p.upstreamOperation, typeName)
	p.upstreamOperation.AddVariableDefinitionToOperationDefinition(p.nodes[0].Ref, variableValue, importedType)

	variable := &resolve.ObjectVariable{
		Path:     argumentConfiguration.SourcePath,
		Renderer: resolve.NewJSONVariableRenderer(),
	}

	objectVariableName, exists := p.variables.AddVariable(variable)
	if !exists {
		p.upstreamVariables, _ = p.setUpstreamVariable(p.upstreamVariables, string(variableName), []byte(objectVariableName))
	}
}

const (
	normalizationFailedErrMsg  = "upstream operation: normalization failed: %s"
	printOperationFailedErrMsg = "upstream operation: failed to print: %s"
)

func (p *Planner[T]) debugPrintOperationOnEnter(kind ast.NodeKind, ref int) {
	if !p.debug {
		return
	}

	switch kind {
	case ast.NodeKindField:
		fieldName := p.visitor.Operation.FieldNameString(ref)
		p.DebugPrint("EnterField : ", fieldName, " ref: ", ref)
	case ast.NodeKindInlineFragment:
		fragmentTypeCondition := p.visitor.Operation.InlineFragmentTypeConditionNameString(ref)
		p.DebugPrint("EnterInlineFragment : ", fragmentTypeCondition, " ref: ", ref)
	case ast.NodeKindSelectionSet:
		p.DebugPrint("EnterSelectionSet", " ref: ", ref)
	}
	p.debugPrintOperation()
}

func (p *Planner[T]) debugPrintOperationOnLeave(kind ast.NodeKind, ref int) {
	if !p.debug {
		return
	}

	switch kind {
	case ast.NodeKindField:
		fieldName := p.visitor.Operation.FieldNameString(ref)
		p.DebugPrint("LeaveField : ", fieldName, " ref: ", ref)
	case ast.NodeKindInlineFragment:
		fragmentTypeCondition := p.visitor.Operation.InlineFragmentTypeConditionNameString(ref)
		p.DebugPrint("LeaveInlineFragment : ", fragmentTypeCondition, " ref: ", ref)
	case ast.NodeKindSelectionSet:
		p.DebugPrint("LeaveSelectionSet", " ref: ", ref)
	}
	p.debugPrintOperation()
}

func (p *Planner[T]) debugPrintOperation() {
	if !p.debug {
		return
	}

	op, _ := astprinter.PrintStringIndentDebug(p.upstreamOperation, "  ")
	p.DebugPrint("printed operation:\n", op)
}

func (p *Planner[T]) DebugPrint(args ...any) {
	if !p.debug {
		return
	}

	p.debugPrintln(args...)
}

func (p *Planner[T]) debugPrintln(args ...any) {
	var fetchUrl string
	if p.config.fetch != nil {
		fetchUrl = p.config.fetch.URL
	}
	allArgs := []any{fmt.Sprintf("[planner_id: %d] [ds_name: %s ds_hash: %d url: %s] ", p.id, p.dataSourceConfig.Name(), p.dataSourceConfig.Hash(), fetchUrl)}
	allArgs = append(allArgs, args...)
	fmt.Println(allArgs...)
}

func (p *Planner[T]) debugPrintQueryPlan(operation *ast.Document) {
	if !p.enableDebugPrintQueryPlan {
		return
	}

	printedOperation, err := astprinter.PrintStringIndent(operation, "    ")
	if err != nil {
		p.stopWithError(errors.WithStack(fmt.Errorf("debugPrintQueryPlan: failed to print operation: %w", err)))
		return
	}

	args := []any{
		"Execution plan:\n",
		"Planner path: ",
		p.dataSourcePlannerConfig.ParentPath,
		"\n",
	}

	if len(p.upstreamVariables) > 0 {
		args = append(args,
			"variables:\n",
			string(p.upstreamVariables),
			"\n")
	}

	if p.hasFederationRoot && p.dataSourcePlannerConfig.HasRequiredFields() { // IsRepresentationsQuery
		args = append(args, "Representations:\n")
		for _, cfg := range p.dataSourcePlannerConfig.RequiredFields {
			key, report := plan.QueryPlanRequiredFieldsFragment(cfg.TypeName, cfg.FieldName, cfg.SelectionSet)
			if report.HasErrors() {
				continue
			}
			printedKey, err := astprinter.PrintStringIndent(key, "    ")
			if err != nil {
				p.stopWithError(errors.WithStack(fmt.Errorf("debugPrintQueryPlan: failed to print fragment for required fields: %w", err)))
				return
			}
			args = append(args, printedKey, "\n")
		}
	}

	args = append(args,
		"operation:\n",
		printedOperation)

	p.debugPrintln(args...)
}

func (p *Planner[T]) generateQueryPlansForFetchConfiguration(operation *ast.Document) {
	if !p.includeQueryPlanInFetchConfiguration {
		return
	}
	// Defer the pretty operation print for recorded entity fetches: a merged
	// fetch re-prints its own document, and surviving (unmerged) fetches have
	// their QueryPlan.Query rendered by the renderSubgraphInputs postprocess
	// stage. DependsOnFields is always built (needed per-member even after
	// merge), so only the .Query string is deferred.
	deferQuery := p.recordUpstreamVariables && (p.requiresEntityFetch() || p.requiresEntityBatchFetch())
	var query string
	if !deferQuery {
		printed, err := astprinter.PrintStringIndent(operation, "    ")
		if err != nil {
			p.stopWithError(errors.WithStack(fmt.Errorf("generateQueryPlansForFetchConfiguration: failed to print operation: %w", err)))
			return
		}
		query = printed
	}
	var (
		representations []resolve.Representation
	)
	if p.hasFederationRoot && p.dataSourcePlannerConfig.HasRequiredFields() { // IsRepresentationsQuery
		representations = make([]resolve.Representation, len(p.dataSourcePlannerConfig.RequiredFields))
		for i, cfg := range p.dataSourcePlannerConfig.RequiredFields {
			fragmentAst, report := plan.QueryPlanRequiredFieldsFragment(cfg.TypeName, cfg.FieldName, cfg.SelectionSet)
			if report.HasErrors() {
				p.stopWithError(errors.WithStack(fmt.Errorf("generateQueryPlansForFetchConfiguration: failed to build fragment for required fields: %w", report)))
				return
			}
			printedFragment, err := astprinter.PrintStringIndent(fragmentAst, "    ")
			if err != nil {
				p.stopWithError(errors.WithStack(fmt.Errorf("generateQueryPlansForFetchConfiguration: failed to print fragment for required fields: %w", err)))
				return
			}
			dependency := resolve.Representation{
				TypeName:  cfg.TypeName,
				FieldName: cfg.FieldName,
				Fragment:  printedFragment,
			}
			if cfg.FieldName == "" {
				dependency.Kind = resolve.RepresentationKindKey
			} else {
				dependency.Kind = resolve.RepresentationKindRequires
			}
			representations[i] = dependency
		}
	}
	p.queryPlan = &resolve.QueryPlan{
		DependsOnFields: representations,
		Query:           query,
	}
}

// printOperation returns normalized and validated upstream operation, optionally minified.
// Errors encountered during processing terminate the operation, and nils are returned.
func (p *Planner[T]) printOperation() (operationBytes []byte, variablesBytes []byte) {

	kit := p.getKit()
	defer p.releaseKit(kit)

	// create empty operation and definition documents
	definition, err := p.config.UpstreamSchema()
	if err != nil {
		p.stopWithError(errors.WithStack(fmt.Errorf("printOperation planner id: %d: failed to read upstream schema: %w", p.id, err)))
		return nil, nil
	}

	// When datasource is nested and definition's query type does not contain operation field
	// we have to replace a query type with a current root type.
	p.replaceQueryType(definition)

	p.mergeRepeatedFields()

	// When conditional selections exist on this fetch (Tier 2 or conditional gRPC),
	// preserve the upstream AST node refs intact for SubgraphQueryTemplate / gRPC
	// compilation (skipping destructive merging/flattening and structural astminify).
	preserveForConditional := p.hasConditionalSelections || (p.config.grpc != nil && p.dataSourcePlannerConfig.Options.EnableConditionalPlanning)

	if !preserveForConditional {
		// normalize upstream operation
		kit.normalizer.NormalizeOperation(p.upstreamOperation, definition, kit.report)
		if kit.report.HasErrors() {
			p.stopWithError(errors.WithStack(fmt.Errorf("printOperation planner id: %d: normalization failed: %w", p.id, kit.report)))
			return nil, nil
		}
	}

	if len(p.upstreamOperation.Input.Variables) > 0 {
		variablesBytes = make([]byte, len(p.upstreamOperation.Input.Variables))
		copy(variablesBytes, p.upstreamOperation.Input.Variables)
	}

	kit.validator.Validate(p.upstreamOperation, definition, kit.report)
	if kit.report.HasErrors() {
		p.stopWithError(errors.WithStack(fmt.Errorf("printOperation planner id: %d: validation failed: %w", p.id, kit.report)))
		return nil, nil
	}

	p.generateQueryPlansForFetchConfiguration(p.upstreamOperation)
	p.debugPrintQueryPlan(p.upstreamOperation)

	// print upstream operation
	err = kit.printer.Print(p.upstreamOperation, kit.buf)
	if err != nil {
		p.stopWithError(errors.WithStack(fmt.Errorf("printOperation planner id: %d: failed to print: %w", p.id, err)))
		return nil, nil
	}

	rawOperationBytes := make([]byte, kit.buf.Len())
	copy(rawOperationBytes, kit.buf.Bytes())

	// gRPC DataSource and Tier 2 conditional templates require structural minification to be disabled.
	if p.minifier != nil && !p.config.IsGRPC() && !preserveForConditional && len(rawOperationBytes) > 140 {
		kit.buf.Reset()
		madeReplacements, err := p.minifier.Minify(rawOperationBytes, definition, astminify.MinifyOptions{
			SortAST: true,
			Pretty:  false,
		}, kit.buf)
		if err != nil {
			p.stopWithError(errors.WithStack(fmt.Errorf("printOperation planner id: %d: failed to minify: %w", p.id, err)))
			return nil, nil
		}
		if madeReplacements && kit.buf.Len() < len(rawOperationBytes) {
			rawOperationBytes = rawOperationBytes[:kit.buf.Len()]
			copy(rawOperationBytes, kit.buf.Bytes())
		}
	}

	return rawOperationBytes, variablesBytes
}

func (p *Planner[T]) stopWithError(err error) {
	p.visitor.Walker.StopWithInternalErr(err)
}

/*
replaceQueryType - sets definition query type to a current root type.
Helps to do a normalization of the upstream query for a nested datasource.
Skips replace when:
1. datasource is not nested;
2. federation is enabled;
3. query type contains an operation field;

Example transformation:
Original schema definition:

	type Query {
		serviceOne(serviceOneArg: String): ServiceOneResponse
		serviceTwo(serviceTwoArg: Boolean): ServiceTwoResponse
	}

	type ServiceOneResponse {
		fieldOne: String!
		countries: [Country!]! # nested datasource without explicit field path
	}

	type ServiceTwoResponse {
		fieldTwo: String
		serviceOneField: String
		serviceOneResponse: ServiceOneResponse # nested datasource with implicit field path "serviceOne"
	}

	type Country {
		name: String!
	}

`serviceOneResponse` field of a `ServiceTwoResponse` is nested but has a field path that exists on the Query type
- In this case definition will not be modified

`countries` field of a `ServiceOneResponse` is nested and not present on the Query type
- In this case query type of definition will be replaced with a `ServiceOneResponse`

Modified schema definition:

	schema {
	   query: ServiceOneResponse
	}

	type ServiceOneResponse {
	   fieldOne: String!
	   countries: [Country!]!
	}

	type ServiceTwoResponse {
	   fieldTwo: String
	   serviceOneField: String
	   serviceOneResponse: ServiceOneResponse
	}

	type Country {
	   name: String!
	}

Refer to pkg/engine/datasource/graphql_datasource/graphql_datasource_test.go:632
Case name: TestGraphQLDataSource/nested_graphql_engines

If we didn't do this transformation, the normalization would fail because it's not possible
to traverse the AST as there's a mismatch between the upstream Operation and the schema.

If the nested Query can be rewritten so that it's a valid Query against the existing schema, fine.
However, when rewriting the nested Query onto the schema's Query type,
it might be the case that no FieldDefinition exists for the rewritten root field.
In that case, we transform the schema so that normalization and printing of the upstream Query succeeds.
*/
func (p *Planner[T]) replaceQueryType(definition *ast.Document) {
	if !p.dataSourcePlannerConfig.IsNested || p.config.IsFederationEnabled() {
		return
	}

	queryTypeName := definition.Index.QueryTypeName
	queryNode, exists := definition.Index.FirstNodeByNameBytes(queryTypeName)
	if !exists || queryNode.Kind != ast.NodeKindObjectTypeDefinition {
		return
	}

	// check that query type has rootFieldName within its fields
	hasField := definition.FieldDefinitionsContainField(definition.ObjectTypeDefinitions[queryNode.Ref].FieldsDefinition.Refs, []byte(p.rootFieldName))
	if hasField {
		return
	}

	definition.RemoveObjectTypeDefinition(definition.Index.QueryTypeName)
	definition.ReplaceRootOperationTypeDefinition(p.rootTypeName, ast.OperationTypeQuery)
}

// normalizeOperation normalizes operation against definition.
func (p *Planner[T]) normalizeOperation(operation, definition *ast.Document, report *operationreport.Report) (ok bool) {
	report.Reset()
	normalizer := astnormalization.NewWithOpts(
		// we should not extract variables from the upstream operation as they will be lost
		// cause when we are building an input we use our own variables
		astnormalization.WithRemoveFragmentDefinitions(),
		astnormalization.WithRemoveUnusedVariables(),
		astnormalization.WithInlineFragmentSpreads(),
	)
	normalizer.NormalizeOperation(operation, definition, report)

	return !report.HasErrors()
}

// handleFieldAlias determines the appropriate field name and alias for a given field reference.
func (p *Planner[T]) handleFieldAlias(ref int) (newFieldName string, alias ast.Alias) {
	fieldName := p.visitor.Operation.FieldNameString(ref)
	alias = ast.Alias{
		IsDefined: p.visitor.Operation.FieldAliasIsDefined(ref),
	}

	if alias.IsDefined {
		aliasBytes := p.visitor.Operation.FieldAliasBytes(ref)
		alias.Name = p.upstreamOperation.Input.AppendInputBytes(aliasBytes)
	}

	typeName := p.visitor.Walker.EnclosingTypeDefinition.NameString(p.visitor.Definition)
	for i := range p.visitor.Config.Fields {
		isDesiredField := p.visitor.Config.Fields[i].TypeName == typeName &&
			p.visitor.Config.Fields[i].FieldName == fieldName

		// check that we are on a desired field and field path contains a single element - mapping is plain
		if isDesiredField && len(p.visitor.Config.Fields[i].Path) == 1 {
			// define alias when mapping path differs from fieldName and no alias has been defined
			if p.visitor.Config.Fields[i].Path[0] != fieldName && !alias.IsDefined {
				alias.IsDefined = true
				aliasBytes := p.visitor.Operation.FieldNameBytes(ref)
				alias.Name = p.upstreamOperation.Input.AppendInputBytes(aliasBytes)
			}

			if p.visitor.Config.Fields[i].Path[0] != fieldName {
				p.hasFieldRename = true
			}
			// override fieldName with mapping path value
			fieldName = p.visitor.Config.Fields[i].Path[0]

			// when provided field is a root type field save new field name
			if ref == p.rootFieldRef {
				p.rootFieldName = fieldName
			}

			break
		}
	}
	return fieldName, alias
}

// addField adds a field referenced by ref to the upstream operation.
func (p *Planner[T]) addField(ref int) (upstreamFieldRef int) {
	fieldName, alias := p.handleFieldAlias(ref)

	field := p.upstreamOperation.AddField(ast.Field{
		Name:  p.upstreamOperation.Input.AppendInputString(fieldName),
		Alias: alias,
	})

	selection := ast.Selection{
		Kind: ast.SelectionKindField,
		Ref:  field.Ref,
	}

	p.upstreamOperation.AddSelection(p.nodes[len(p.nodes)-1].Ref, selection)
	p.nodes = append(p.nodes, field)
	p.recordUpstreamFieldCondition(ref, field.Ref)

	return field.Ref
}

type OnWsConnectionInitCallback func(ctx context.Context, url string, header http.Header) (json.RawMessage, error)

type printKit struct {
	buf        *bytes.Buffer // output goes here
	parser     *astparser.Parser
	printer    *astprinter.Printer
	validator  *astvalidation.OperationValidator
	normalizer *astnormalization.OperationNormalizer
	report     *operationreport.Report
}

func newPrintKitPool(validationOptions ...astvalidation.Option) *sync.Pool {
	return &sync.Pool{
		New: func() any {
			validator := astvalidation.DefaultOperationValidator(validationOptions...)
			// as we are creating operation programmatically in the graphql datasource planner,
			// we need to catch incorrect behavior of the planner
			// as graphql datasource planner should visit only selection sets which has fields,
			// landed to the current planner
			validator.RegisterRule(astvalidation.ValidateEmptySelectionSets())

			return &printKit{
				buf:       &bytes.Buffer{},
				parser:    astparser.NewParser(),
				printer:   astprinter.NewPrinter(nil),
				validator: validator,
				normalizer: astnormalization.NewWithOpts(
					astnormalization.WithExtractVariables(),
					astnormalization.WithRemoveFragmentDefinitions(),
					astnormalization.WithRemoveUnusedVariables(),
					astnormalization.WithInlineFragmentSpreads(),
				),
				report: &operationreport.Report{},
			}
		},
	}
}

var (
	defaultPrintKitPool     = newPrintKitPool()
	relaxedPrintKitPool     *sync.Pool
	relaxedPrintKitPoolOnce sync.Once
)

func getRelaxedPrintKitPool() *sync.Pool {
	relaxedPrintKitPoolOnce.Do(func() {
		relaxedPrintKitPool = newPrintKitPool(astvalidation.WithRelaxFieldSelectionMergingNullability())
	})
	return relaxedPrintKitPool
}

type Factory[T Configuration] struct {
	executionContext     context.Context
	httpClient           *http.Client
	rpcTransport         grpcdatasource.RPCTransport
	rpcTransportProvider func() grpcdatasource.RPCTransport
	subscriptionClient   GraphQLSubscriptionClient
	printKitPool         *sync.Pool
}

// NewFactory (HTTP) creates a new factory for the GraphQL datasource planner
// Graphql Datasource could be stateful in case you are using subscriptions,
// make sure you are using the same execution context for all datasources
func NewFactory(executionContext context.Context, httpClient *http.Client, subscriptionClient GraphQLSubscriptionClient) (*Factory[Configuration], error) {
	if executionContext == nil {
		return nil, fmt.Errorf("execution context is required")
	}
	if httpClient == nil {
		return nil, fmt.Errorf("http client is required")
	}
	if subscriptionClient == nil {
		return nil, fmt.Errorf("subscription client is required")
	}

	return &Factory[Configuration]{
		executionContext:   executionContext,
		httpClient:         httpClient,
		subscriptionClient: subscriptionClient,
	}, nil
}

// NewFactoryGRPC creates a gRPC factory for the GraphQL datasource planner.
// Graphql Datasource could be stateful in case you are using subscriptions,
// make sure you are using the same execution context for all datasources.
func NewFactoryGRPC(executionContext context.Context, grpcClient grpc.ClientConnInterface) (*Factory[Configuration], error) {
	if executionContext == nil {
		return nil, fmt.Errorf("execution context is required")
	}

	if grpcClient == nil {
		return nil, fmt.Errorf("grpc client is required")
	}

	return &Factory[Configuration]{
		executionContext: executionContext,
		rpcTransport:     grpcdatasource.NewGRPCTransport(grpcClient),
	}, nil
}

// NewFactoryGRPCClientProvider creates a new factory for the GraphQL datasource planner
// This factory is used when the gRPC client is provided by a function.
// This is useful when you don't want to provide a static client to the factory and let the consumer
// decide how to provide the client to the datasource.
// For example, when you need to recreate the client in case of a connection error.
func NewFactoryGRPCClientProvider(executionContext context.Context, clientProvider func() grpc.ClientConnInterface) (*Factory[Configuration], error) {
	if executionContext == nil {
		return nil, fmt.Errorf("execution context is required")
	}

	if clientProvider == nil {
		return nil, fmt.Errorf("provider function is required")
	}

	transportProvider := func() grpcdatasource.RPCTransport {
		client := clientProvider()
		if client == nil {
			return nil
		}
		return grpcdatasource.NewGRPCTransport(client)
	}

	return &Factory[Configuration]{
		executionContext:     executionContext,
		rpcTransportProvider: transportProvider,
	}, nil
}

// NewFactoryRPCTransport creates an RPC transport factory for the GraphQL
// datasource planner. Callers can provide either a gRPC or Connect RPCTransport.
func NewFactoryRPCTransport(executionContext context.Context, rpcTransport grpcdatasource.RPCTransport) (*Factory[Configuration], error) {
	if executionContext == nil {
		return nil, fmt.Errorf("execution context is required")
	}

	if rpcTransport == nil {
		return nil, fmt.Errorf("rpc transport is required")
	}

	return &Factory[Configuration]{
		executionContext: executionContext,
		rpcTransport:     rpcTransport,
	}, nil
}

func (p *Planner[T]) getKit() *printKit {
	pool := p.printKitPool
	if pool == nil {
		pool = defaultPrintKitPool
	}
	return pool.Get().(*printKit)
}

func (p *Planner[T]) releaseKit(kit *printKit) {
	kit.buf.Reset()
	kit.report.Reset()
	pool := p.printKitPool
	if pool == nil {
		pool = defaultPrintKitPool
	}
	pool.Put(kit)
}

// EnableSubgraphFieldSelectionMergingNullabilityRelaxation implements
// plan.SubgraphFieldSelectionMergingNullabilityRelaxer. It configures the
// factory to use a shared pool whose validator allows differing nullability
// on fields in non-overlapping concrete types.
func (f *Factory[T]) EnableSubgraphFieldSelectionMergingNullabilityRelaxation() {
	f.printKitPool = getRelaxedPrintKitPool()
}

func (f *Factory[T]) getPrintKitPool() *sync.Pool {
	if f.printKitPool != nil {
		return f.printKitPool
	}
	return defaultPrintKitPool
}

func (f *Factory[T]) Planner(logger abstractlogger.Logger) plan.DataSourcePlanner[T] {
	rpcTransport := f.rpcTransport
	if f.rpcTransportProvider != nil {
		rpcTransport = f.rpcTransportProvider()
	}

	return &Planner[T]{
		fetchClient:        f.httpClient,
		rpcTransport:       rpcTransport,
		subscriptionClient: f.subscriptionClient,
		printKitPool:       f.getPrintKitPool(),
	}
}

func (f *Factory[T]) Context() context.Context {
	return f.executionContext
}

func (f *Factory[T]) UpstreamSchema(dataSourceConfig plan.DataSourceConfiguration[T]) (*ast.Document, bool) {
	cfg := Configuration(dataSourceConfig.CustomConfiguration())

	schema, err := cfg.UpstreamSchema()
	if err != nil {
		return nil, false
	}

	return schema, true
}

func (f *Factory[T]) PlanningBehavior() plan.DataSourcePlanningBehavior {
	b := plan.DataSourcePlanningBehavior{
		MergeAliasedRootNodes:      true,
		OverrideFieldPathFromAlias: true,
		AllowPlanningTypeName:      true,
		AlwaysFlattenFragments:     f.rpcTransport != nil || f.rpcTransportProvider != nil,
	}
	return b
}

type Source struct {
	httpClient *http.Client
}

// CanBorrowFetchInput reports whether source reads its input only during
// Load or LoadWithFiles and hands ownership of its response to the loader.
// A wrapper embedding Source may override either method.
func (s *Source) CanBorrowFetchInput(source resolve.DataSource) bool {
	return source == s
}

// CanBorrowHeaders reports whether source leaves the headers of Load to httpclient.Do.
// A wrapper embedding Source may change them.
func (s *Source) CanBorrowHeaders(source resolve.DataSource) bool {
	return source == s
}

func (s *Source) compactAndUnNullVariables(input []byte) []byte {
	undefined := httpclient.UndefinedVariables(input)
	if len(undefined) == 0 {
		return input
	}
	variables, kind, end, err := jsonparser.Get(input, "body", "variables")
	if err != nil || kind != jsonparser.Object {
		return input
	}

	// ObjectEach reports the end of each value. On the first deletion,
	// copy the prefix through the last kept value into a separate slice.
	// Keep the remaining entries in their original order and encoding.
	start := end - len(variables)
	prev := 1 // skip the opening brace
	var out []byte
	err = jsonparser.ObjectEach(variables, func(key, _ []byte, kind jsonparser.ValueType, offset int) error {
		if kind == jsonparser.Null && slices.Contains(undefined, string(key)) {
			if out == nil {
				out = make([]byte, 0, len(input))
				out = append(out, input[:start+prev]...)
			}
		} else if out != nil {
			if len(out) > start+1 {
				out = append(out, ',')
			}
			out = append(out, bytes.TrimLeft(variables[prev:offset], ", \t\n\r")...)
		}
		prev = offset
		return nil
	})
	if err != nil || out == nil {
		return input
	}
	return append(out, input[end-1:]...)
}

// removeEmptyObjects removes empty objects from JSON: {"b": "b", "c": {}} -> {"b": "b"}
func (s *Source) removeEmptyObjects(variables []byte) []byte {
	var changed bool
	for {
		variables, changed = s.replaceEmptyObject(variables)
		if !changed {
			break
		}
	}
	return variables
}

func (s *Source) replaceEmptyObject(variables []byte) ([]byte, bool) {
	if i := bytes.Index(variables, []byte(":{}")); i != -1 {
		end := i + 3
		hasTrailingComma := false
		if variables[end] == ',' {
			end++
			hasTrailingComma = true
		}
		startQuote := bytes.LastIndex(variables[:i-2], []byte("\""))
		if !hasTrailingComma && variables[startQuote-1] == ',' {
			startQuote--
		}
		return append(variables[:startQuote], variables[end:]...), true
	}

	return variables, false
}

func (s *Source) LoadWithFiles(ctx context.Context, headers http.Header, input []byte, files []*httpclient.FileUpload) (data []byte, err error) {
	input = s.compactAndUnNullVariables(input)
	return httpclient.DoMultipartForm(s.httpClient, ctx, headers, input, files)
}

func (s *Source) Load(ctx context.Context, headers http.Header, input []byte) (data []byte, err error) {
	input = s.compactAndUnNullVariables(input)
	return httpclient.Do(s.httpClient, ctx, headers, input)
}

type GraphQLSubscriptionClient interface {
	// Subscribe to the origin source. The implementation must not block the calling goroutine.
	Subscribe(ctx *resolve.Context, options GraphQLSubscriptionOptions, updater resolve.SubscriptionUpdater) error
}

type GraphQLSubscriptionOptions struct {
	URL                                     string              `json:"url"`
	InitialPayload                          json.RawMessage     `json:"initial_payload"`
	Body                                    GraphQLBody         `json:"body"`
	Header                                  http.Header         `json:"header"`
	UseSSE                                  bool                `json:"use_sse"`
	SSEMethodPost                           bool                `json:"sse_method_post"`
	ForwardedClientHeaderNames              []string            `json:"forwarded_client_header_names"`
	ForwardedClientHeaderRegularExpressions []RegularExpression `json:"forwarded_client_header_regular_expressions"`
	WsSubProtocol                           string              `json:"ws_sub_protocol"`
	readTimeout                             time.Duration
	pingInterval                            time.Duration
	pingTimeout                             time.Duration
}

type GraphQLBody struct {
	Query         string          `json:"query,omitempty"`
	OperationName string          `json:"operationName,omitempty"`
	Variables     json.RawMessage `json:"variables,omitempty"`
	Extensions    json.RawMessage `json:"extensions,omitempty"`
}

type RegularExpression struct {
	Pattern     *regexp.Regexp
	NegateMatch bool
}

type SubscriptionSource struct {
	client                 GraphQLSubscriptionClient
	subscriptionOnStartFns []SubscriptionOnStartFn
}

func (s *SubscriptionSource) HashTriggerInput(input []byte, xxh *xxhash.Digest) error {
	_, err := xxh.Write(input)
	return err
}

// Negotiate accepts every input. Plain GraphQL subscriptions have nothing to negotiate.
func (s *SubscriptionSource) Negotiate(_ *resolve.Context, _ []byte) (resolve.NegotiatedParams, error) {
	return resolve.NegotiatedParams{}, nil
}

// Start the subscription. The updater is called on new events. Start needs to be called in a separate goroutine.
func (s *SubscriptionSource) Start(ctx *resolve.Context, headers http.Header, input []byte, updater resolve.SubscriptionUpdater) error {
	var options GraphQLSubscriptionOptions
	err := json.Unmarshal(input, &options)
	if err != nil {
		return err
	}
	options.Header = headers
	if options.Body.Query == "" {
		return resolve.ErrUnableToResolve
	}
	return s.client.Subscribe(ctx, options, updater)
}

// SubscriptionOnStart is called when a subscription is started.
// Hooks are invoked sequentially, short-circuiting on the first error.
func (s *SubscriptionSource) SubscriptionOnStart(ctx resolve.StartupHookContext, input []byte) error {
	for _, fn := range s.subscriptionOnStartFns {
		err := fn(ctx, input)
		if err != nil {
			return err
		}
	}

	return nil
}
