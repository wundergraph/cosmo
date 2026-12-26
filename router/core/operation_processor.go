package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/buger/jsonparser"
	"github.com/cespare/xxhash/v2"
	"github.com/dgraph-io/ristretto/v2"
	"github.com/pkg/errors"
	"github.com/tidwall/sjson"

	fastjson "github.com/wundergraph/astjson"

	"github.com/wundergraph/cosmo/router/internal/operationmanifest"
	"github.com/wundergraph/cosmo/router/internal/persistedoperation"
	"github.com/wundergraph/cosmo/router/internal/sievecache"
	"github.com/wundergraph/cosmo/router/internal/unsafebytes"
	"github.com/wundergraph/cosmo/router/pkg/config"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/apollocompatibility"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization/uploads"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvalidation"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/middleware/operation_complexity"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/variablesvalidation"
)

var (
	// The normalizer selects by name. The selected operation gets a temporary name,
	// and its original name back before printing.
	staticOperationName = []byte("O")
	// otherOperationName is given to another operation called like the temporary name.
	// No GraphQL operation can have it.
	otherOperationName = []byte("$")
)

type ParsedOperation struct {
	// ID represents a unique-ish ID for the operation calculated by hashing
	// its normalized representation.
	ID uint64

	// InternalID is the internal ID of the operation calculated by hashing
	// its normalized representation with the original operation name and normalized variables.
	InternalID uint64

	// Sha256Hash is the sha256 hash of the original operation query sent by the client.
	Sha256Hash string

	// Type is a string representing the operation type. One of "query", "mutation", "subscription".
	Type           string
	Variables      *fastjson.Object
	VariablesHash  uint64
	RemapVariables map[string]string

	// NormalizedRepresentation is the normalized representation of the operation as a string.
	// This is provided for modules to be able to access the operation.
	// Only available after the operation has been normalized.
	NormalizedRepresentation string

	Request                    GraphQLRequest
	GraphQLRequestExtensions   GraphQLRequestExtensions
	IsPersistedOperation       bool
	PersistedOperationCacheHit bool

	// NormalizationCacheHit is set to true if the request is a non-persisted operation,
	// and the normalized operation was loaded from cache.
	NormalizationCacheHit bool

	InlineArguments []astnormalization.InlineArgument
}

func (o *ParsedOperation) IDString() string {
	return strconv.FormatUint(o.ID, 10)
}

type invalidExtensionsTypeError jsonparser.ValueType

func (e invalidExtensionsTypeError) Error() string {
	return fmt.Sprintf("invalid extensions type: %s, most be object or null", jsonparser.ValueType(e))
}

func (e invalidExtensionsTypeError) Message() string {
	return e.Error()
}

func (e invalidExtensionsTypeError) StatusCode() int {
	return http.StatusBadRequest
}

func (e invalidExtensionsTypeError) ExtensionCode() string {
	return ""
}

var (
	_ HttpError = invalidExtensionsTypeError(0)
)

type OperationProcessorOptions struct {
	Executor                            *Executor
	MaxOperationSizeInBytes             int64
	PersistedOperationClient            *persistedoperation.Client
	AutomaticPersistedOperationCacheTtl int

	EnablePersistedOperationsCache                         bool
	ParseKitPoolSize                                       int
	IntrospectionEnabled                                   bool
	ApolloCompatibilityFlags                               config.ApolloCompatibilityFlags
	ApolloRouterCompatibilityFlags                         config.ApolloRouterCompatibilityFlags
	DisableExposingVariablesContentOnValidationError       bool
	AllowInt64VariableValues                               bool
	RelaxSubgraphOperationFieldSelectionMergingNullability bool
	AllowStringLiteralsForEnums                            bool
	ComplexityLimits                                       *config.ComplexityLimits
	CostControl                                            *config.CostControl
	ParserTokenizerLimits                                  astparser.TokenizerLimits
	NormalizationLimits                                    astnormalization.Limits
	OperationNameLengthLimit                               int
	EnableDefer                                            bool
	EnableConditionalPlanning                              bool
	ValidateInlineArguments                                config.ValidateInlineArguments

	// Caches is required.
	Caches *OperationCaches
}

// OperationProcessor provides shared resources to the parseKit and OperationKit.
// It should be only instantiated once and shared across requests
type OperationProcessor struct {
	executor                 *Executor
	maxOperationSizeInBytes  int64
	persistedOperationClient *persistedoperation.Client
	operationCache           *OperationCache
	caches                   *OperationCaches
	parseKits                sync.Pool
	parseKitSemaphore        chan struct{}
	introspectionEnabled     bool
	parseKitOptions          *parseKitOptions
	complexityLimits         *config.ComplexityLimits
	costControl              *config.CostControl
	parserTokenizerLimits    astparser.TokenizerLimits
	operationNameLengthLimit int
}

// Only directive-free documents qualify, so the normalization key for an
// exact match is independent of request variables.
type parseMemo struct {
	query, name, operationType string
}

// parseKit is a helper struct to parse, normalize and validate operations
type parseKit struct {
	recentParses  [8]parseMemo
	nextParse     int
	numOperations int
	parser        *astparser.Parser
	doc           *ast.Document

	// keyGen is used to calculate caching keys. Always "Reset" it after "Sum64".
	keyGen *xxhash.Digest
	// keyText holds the query of a normalization key, see appendQueryTokens.
	keyText []byte

	sha256Hash          hash.Hash
	staticNormalizer    *astnormalization.OperationNormalizer
	variablesNormalizer *astnormalization.VariablesNormalizer
	variablesRemapper   *astnormalization.VariablesMapper
	printer             *astprinter.Printer
	normalizedOperation *bytes.Buffer
	variablesValidator  *variablesvalidation.VariablesValidator
	operationValidator  *astvalidation.OperationValidator

	// inlineArgumentsIncludePersisted controls whether persisted operations are
	// subject to inline-argument detection. When false, persisted operations are
	// exempted per run via astnormalization.RunOptions.SkipInlineArguments.
	inlineArgumentsIncludePersisted bool
}

type persistedOperationVariableNames struct {
	manifestRevision string
	names            []string
}

type OperationCache struct {
	persistedOperationVariableNames     map[string]persistedOperationVariableNames
	persistedOperationVariableNamesLock *sync.RWMutex

	automaticPersistedOperationCacheTtl float64

	persistedOperationNormalizationCache *ristretto.Cache[uint64, NormalizationCacheEntry]
	normalizationCache                   *sievecache.Cache[NormalizationCacheEntry]
	variablesNormalizationCache          *sievecache.Cache[VariablesNormalizationCacheEntry]
	remapVariablesCache                  *sievecache.Cache[RemapVariablesCacheEntry]
	complexityCache                      *sievecache.Cache[ComplexityCacheEntry]
	validationCache                      *sievecache.Cache[bool]
	operationHashCache                   *sievecache.Cache[string]
}

// OperationKit provides methods to parse, normalize and validate operations.
// After each step, the operation is available as a ParsedOperation.
// It must be created for each request and freed after the request is done.
type OperationKit struct {
	preparedVariables        string // the variables of an exact body match
	requestVariables         *fastjson.Value
	prepared                 *preparedOperation
	cache                    *OperationCache
	operationDefinitionRef   int
	originalOperationNameRef ast.ByteSliceReference
	operationProcessor       *OperationProcessor
	kit                      *parseKit
	parsedOperation          *ParsedOperation
	introspectionEnabled     bool
	pooled                   bool
	validated                bool
	rememberParse            bool
	reusedParse              bool
	deferIntermediateParse   bool
	pendingParse             bool
	variableProgram          *atomic.Pointer[variableProgram]

	// pendingNormalizationCacheEntry holds the normalization cache entry of a non-persisted
	// operation until ValidateOperation passes. A document that fails validation must not
	// leave a usable cache entry.
	pendingNormalizationCacheEntry *pendingNormalizationCacheEntry

	// persistedOperationManifest is the manifest snapshot captured when the kit
	// is created. The manifest poller replaces the store's manifest in the
	// background, and custom IDs can keep their ID while their body changes, so
	// every persisted operation lookup, cache key and variable metadata check in
	// this request must read this snapshot instead of the live store.
	persistedOperationManifest *operationmanifest.Manifest

	// persistedOperationKeyHasName is set when the persisted operation was found under the key
	// with the operation name. Such a request doesn't parse, so numOperations doesn't tell.
	persistedOperationKeyHasName bool
}

type GraphQLRequest struct {
	Query         string          `json:"query,omitempty"`
	OperationName string          `json:"operationName,omitempty"`
	Variables     json.RawMessage `json:"variables,omitempty"`
	Extensions    json.RawMessage `json:"extensions,omitempty"`
}

type GraphQLRequestExtensions struct {
	PersistedQuery *GraphQLRequestExtensionsPersistedQuery `json:"persistedQuery"`
}

type GraphQLRequestExtensionsPersistedQuery struct {
	Version    int    `json:"version"`
	Sha256Hash string `json:"sha256Hash"`
}

// isValidHash verifies if the Sha256Hash string is valid and well-formed.
func (pq *GraphQLRequestExtensionsPersistedQuery) isValidHash() bool {
	if len(pq.Sha256Hash) != 64 {
		return false
	}
	_, err := hex.DecodeString(pq.Sha256Hash)
	return err == nil
}

func (pq *GraphQLRequestExtensionsPersistedQuery) HasHash() bool {
	return pq != nil && len(pq.Sha256Hash) > 0
}

type complexityComparison struct {
	field        int
	cachedField  int
	errorMessage string
}

// NewOperationKit creates a new OperationKit. The kit is used to parse, normalize and validate operations.
// It allocates resources that need to be freed by calling OperationKit.Free()
func NewOperationKit(processor *OperationProcessor) *OperationKit {
	return &OperationKit{
		operationProcessor:     processor,
		kit:                    processor.getKit(),
		pooled:                 true,
		operationDefinitionRef: -1,
		cache:                  processor.operationCache,
		parsedOperation:        &ParsedOperation{},
		introspectionEnabled:   processor.introspectionEnabled,

		persistedOperationManifest: processor.persistedOperationClient.ManifestSnapshot(),
	}
}

// NewIndependentOperationKit creates a new OperationKit that does not share resources with other kits.
func NewIndependentOperationKit(processor *OperationProcessor) *OperationKit {
	return &OperationKit{
		operationProcessor:     processor,
		kit:                    createParseKit(processor.parseKitOptions),
		operationDefinitionRef: -1,
		cache:                  processor.operationCache,
		parsedOperation:        &ParsedOperation{},
		introspectionEnabled:   processor.introspectionEnabled,

		persistedOperationManifest: processor.persistedOperationClient.ManifestSnapshot(),
	}
}

// Free releases the resources used by the OperationKit
func (o *OperationKit) Free() {
	if o.pooled {
		o.operationProcessor.freeKit(o.kit)
		o.pooled = false
	}
	o.kit = nil
}

// UnmarshalOperationFromURL loads the operation from the URL and unmarshal it into the ParsedOperation
// It follows the GraphQL over HTTP specification for GET requests https://graphql.github.io/graphql-over-http/draft/#sec-GET
// We always compact the variables and extensions to ensure that we produce easy to parse JSON for the engine
func (o *OperationKit) UnmarshalOperationFromURL(url *url.URL) error {

	values := url.Query()

	query := values.Get("query")
	if query != "" {
		o.parsedOperation.Request.Query = values.Get("query")
	}

	operationName := values.Get("operationName")
	if operationName != "" {
		o.parsedOperation.Request.OperationName = operationName
	}

	variables := values.Get("variables")
	if variables != "" {
		o.parsedOperation.Request.Variables = []byte(variables)
		// Do sanity check early with json because later we parse variables with fastjson,
		// and fastjson produces verbose error messages.
		buf := bytes.NewBuffer(make([]byte, len(o.parsedOperation.Request.Variables))[:0])
		err := json.Compact(buf, o.parsedOperation.Request.Variables)
		if err != nil {
			return fmt.Errorf("error parsing variables: %w", err)
		}
	}

	extensions := values.Get("extensions")
	if extensions != "" {
		o.parsedOperation.Request.Extensions = []byte(extensions)
	}

	return o.unmarshalOperation()
}

// UnmarshalOperationFromBody loads the operation from the request body and unmarshal it into the ParsedOperation.
// This will load operationName, query, variables and extensions from the request body,
// but extension and variables will be unmarshalled as JSON.RawMessage.
// We always compact the variables and extensions to ensure that we produce easy to parse JSON for the engine
func (o *OperationKit) UnmarshalOperationFromBody(data []byte) error {
	err := json.Unmarshal(data, &o.parsedOperation.Request)
	if err != nil {
		return err
	}
	return o.unmarshalOperation()
}

// unmarshalOperation unmarshal the extensions and variables from the request body into the ParsedOperation
// and does some pre-processing on the operation to ensure that the engine can handle it
func (o *OperationKit) unmarshalOperation() error {
	var err error

	// trimmedError removes details not relevant to a user
	trimmedError := func(err error) string {
		var ue *json.UnmarshalTypeError
		if errors.As(err, &ue) {
			return "json: cannot unmarshal " + ue.Value
		}
		return err.Error()
	}

	if o.parsedOperation.Request.Extensions != nil {
		err = json.Unmarshal(o.parsedOperation.Request.Extensions, &o.parsedOperation.GraphQLRequestExtensions)
		if err != nil {
			return &httpGraphqlError{
				message:    fmt.Sprintf("error parsing extensions: %s", trimmedError(err)),
				statusCode: http.StatusBadRequest,
			}
		}
		if pq := o.parsedOperation.GraphQLRequestExtensions.PersistedQuery; pq != nil {
			if err := o.validatePersistedOperationID(pq); err != nil {
				return err
			}

			// Delete persistedQuery from extensions to avoid it being passed to the subgraphs
			o.parsedOperation.Request.Extensions, err = sjson.DeleteBytes(o.parsedOperation.Request.Extensions, "persistedQuery")
			if err != nil {
				return &httpGraphqlError{
					message:    fmt.Sprintf("error deleting persistedQuery from extensions: %s", err),
					statusCode: http.StatusBadRequest,
				}
			}
		}
	}

	if o.parsedOperation.Request.Variables != nil {
		// variables must be a valid JSON object or null
		variables, err := fastjson.ParseBytes(o.parsedOperation.Request.Variables)
		if err != nil {
			return &httpGraphqlError{
				message:    fmt.Sprintf("error parsing variables: %s", err),
				statusCode: http.StatusBadRequest,
			}
		}
		switch variables.Type() {
		case fastjson.TypeNull:
			// set variables to empty object if they are null, so we can later add exported defaults
			// also, other parts of the engine depend on variables being a valid JSON object
			o.parsedOperation.Request.Variables = []byte("{}")
			o.parsedOperation.Variables = fastjson.MustParseBytes(o.parsedOperation.Request.Variables).GetObject()
		case fastjson.TypeObject:
			o.parsedOperation.Variables = variables.GetObject()
		default:
			return &httpGraphqlError{
				message:    "variables must be a JSON object",
				statusCode: http.StatusBadRequest,
			}
		}
	} else {
		// Set variables to an empty object if they are null, so we can add exported defaults later.
		// Also, other parts of the engine depend on variables being a valid JSON object.
		o.parsedOperation.Request.Variables = []byte("{}")
		o.parsedOperation.Variables = fastjson.MustParseBytes(o.parsedOperation.Request.Variables).GetObject()
	}

	// we're doing string matching on the operation name, so we override null with empty string
	if o.jsonIsNull(unsafebytes.StringToBytes(o.parsedOperation.Request.OperationName)) {
		o.parsedOperation.Request.OperationName = ""
	}

	if o.parsedOperation.GraphQLRequestExtensions.PersistedQuery.HasHash() {
		o.parsedOperation.IsPersistedOperation = true
	}

	return nil
}

// APQ IDs must be SHA256 hashes. Published IDs are opaque storage keys.
func (o *OperationKit) validatePersistedOperationID(pq *GraphQLRequestExtensionsPersistedQuery) error {
	if o.operationProcessor.persistedOperationIDsAreQueryHashes() {
		if !pq.isValidHash() {
			return &httpGraphqlError{message: "persistedQuery does not have a valid sha256 hash", statusCode: http.StatusBadRequest}
		}
		return nil
	}
	if len(pq.Sha256Hash) == 0 || len(pq.Sha256Hash) > 250 {
		return &httpGraphqlError{message: "persistedQuery id must be 1-250 characters long", statusCode: http.StatusBadRequest}
	}
	for _, c := range []byte(pq.Sha256Hash) {
		if !isCustomPersistedOperationIDChar(c) {
			return &httpGraphqlError{message: `persistedQuery id must use printable ASCII, without / or \`, statusCode: http.StatusBadRequest}
		}
	}
	return nil
}

// persistedOperationIDsAreQueryHashes reports whether persisted operation IDs must be
// SHA-256 hashes of the request query. This holds unless persisted operation storage
// is configured with APQ disabled, which enables custom IDs.
func (p *OperationProcessor) persistedOperationIDsAreQueryHashes() bool {
	return p.persistedOperationClient == nil || p.persistedOperationClient.APQEnabled()
}

// hasCustomPersistedOperationID reports whether the request's persisted ID is an
// opaque published ID, resolved without checking it against a query. SHA256 IDs
// are never custom: a stored SHA256 ID must be the hash of its body.
func (o *OperationKit) hasCustomPersistedOperationID() bool {
	pq := o.parsedOperation.GraphQLRequestExtensions.PersistedQuery
	return pq.HasHash() &&
		!o.operationProcessor.persistedOperationIDsAreQueryHashes() &&
		!persistedoperation.IsSHA256ID(pq.Sha256Hash)
}

// persistedQueryHashMustMatchQuery reports whether the request supplies both a
// SHA-256 persisted ID and a query, which must hash to that ID.
func (o *OperationKit) persistedQueryHashMustMatchQuery() bool {
	pq := o.parsedOperation.GraphQLRequestExtensions.PersistedQuery
	return pq.HasHash() &&
		o.parsedOperation.Request.Query != "" &&
		(o.operationProcessor.persistedOperationIDsAreQueryHashes() || persistedoperation.IsSHA256ID(pq.Sha256Hash))
}

func (o *OperationKit) computeVariablesHash() {
	_, _ = o.kit.keyGen.Write(o.kit.doc.Input.Variables)
	o.parsedOperation.VariablesHash = o.kit.keyGen.Sum64()
	o.kit.keyGen.Reset()
}

func (o *OperationKit) ComputeOperationSha256() error {
	// Calculate a fast hash of the operation query to save the
	// expensive compute on the same request. We can't use the operation id at this point
	// because the id is generated after normalization. We want to have the hash as soon as possible for
	// observability reasons
	_, _ = o.kit.keyGen.WriteString(o.parsedOperation.Request.Query)
	id := o.kit.keyGen.Sum64()
	o.kit.keyGen.Reset()

	if v, ok := o.cache.operationHashCache.Get(id); ok {
		o.parsedOperation.Sha256Hash = v
		return nil
	}

	_, err := o.kit.sha256Hash.Write(unsafebytes.StringToBytes(o.parsedOperation.Request.Query))
	defer o.kit.sha256Hash.Reset()
	if err != nil {
		return err
	}

	// we're using the hex representation of the sha256 hash
	sha256Hash := hex.EncodeToString(o.kit.sha256Hash.Sum(nil))
	o.cache.operationHashCache.Set(id, sha256Hash, 1)
	o.parsedOperation.Sha256Hash = sha256Hash

	return nil
}

// FetchPersistedOperation fetches the persisted operation from the cache or the client. If the operation is fetched from the cache it returns true.
// UnmarshalOperationFromBody or UnmarshalOperationFromURL must be called before calling this method.
func (o *OperationKit) FetchPersistedOperation(ctx context.Context, clientInfo *ClientInfo) (skipParse bool, isAPQ bool, err error) {
	if o.operationProcessor.persistedOperationClient == nil {
		return false, false, &httpGraphqlError{
			message:    "could not resolve persisted query, feature is not configured",
			statusCode: http.StatusOK,
			kind:       errorKindPersistedQueryNotConfigured,
		}
	}
	fromCache, includeOperationName, err := o.loadPersistedOperationFromCache(clientInfo.Name)
	if err != nil {
		var requestErr *httpGraphqlError
		if errors.As(err, &requestErr) {
			return false, false, requestErr
		}
		return false, false, &httpGraphqlError{
			statusCode: http.StatusInternalServerError,
			message:    "error loading persisted operation from cache",
		}
	}
	if fromCache {
		o.persistedOperationKeyHasName = includeOperationName
		if fromCacheHasTTL, _ := o.persistedOperationCacheKeyHasTtl(clientInfo.Name, includeOperationName); fromCacheHasTTL {
			if err := o.renewAPQTTL(ctx); err != nil {
				return false, false, err
			}
		}
		return true, false, nil
	}

	// If APQ is enabled and the query body is in the request, short-circuit
	if o.parsedOperation.Request.Query != "" && o.operationProcessor.persistedOperationClient.APQEnabled() {
		isAPQ = true

		// If the operation was fetched with APQ, save it again to renew the TTL
		err := o.operationProcessor.persistedOperationClient.SaveOperation(ctx, o.parsedOperation.GraphQLRequestExtensions.PersistedQuery.Sha256Hash, o.parsedOperation.Request.Query)
		if err != nil {
			return false, true, err
		}
	} else {
		var persistedOperationData []byte
		var err error

		persistedOperationData, isAPQ, err = o.operationProcessor.persistedOperationClient.PersistedOperationWithManifest(
			ctx, clientInfo.Name, o.parsedOperation.GraphQLRequestExtensions.PersistedQuery.Sha256Hash,
			o.persistedOperationManifest,
		)
		if err != nil {
			return false, isAPQ, err
		}

		if (!o.operationProcessor.persistedOperationClient.APQEnabled() && len(persistedOperationData) == 0) ||
			(isAPQ && persistedOperationData == nil && o.parsedOperation.Request.Query == "") {
			// Published IDs must resolve; APQ misses need a body to register.
			return false, isAPQ, &persistedoperation.PersistentOperationNotFoundError{
				ClientName: clientInfo.Name,
				Sha256Hash: o.parsedOperation.GraphQLRequestExtensions.PersistedQuery.Sha256Hash,
			}
		}

		// it's important to make a copy of the persisted operation data, because it's used in the cache
		// we might modify it later, so we don't want to modify the cached data
		if persistedOperationData != nil {
			o.parsedOperation.Request.Query = string(persistedOperationData)
			// when we have successfully loaded the operation content from the storage,
			// but it was passed via body instead of hash, we need to mark operation as persisted
			// to populate persisted operation cache
			o.parsedOperation.IsPersistedOperation = true
		}

		// If the operation was fetched with APQ, save it again to renew the TTL
		if isAPQ {
			if err = o.operationProcessor.persistedOperationClient.SaveOperation(ctx, o.parsedOperation.GraphQLRequestExtensions.PersistedQuery.Sha256Hash, o.parsedOperation.Request.Query); err != nil {
				return false, true, err
			}
		}
	}

	return false, isAPQ, nil
}

func (o *OperationKit) renewAPQTTL(ctx context.Context) error {
	sha256Hash := o.parsedOperation.GraphQLRequestExtensions.PersistedQuery.Sha256Hash
	return o.operationProcessor.persistedOperationClient.RenewOperation(ctx, sha256Hash)
}

const (
	schemaIntrospectionFieldName   = "__schema"
	typeIntrospectionFieldName     = "__type"
	typenameIntrospectionFieldName = "__typename"
)

// introspectionRootFields inspects the root selections of the operation in the document.
// It must be called after NormalizeOperation: normalization removes all operations except
// the selected one and inlines fragments, so the document holds only the operation that the
// router executes. When the document does not hold exactly one query operation, both results
// are false.
//
// hasIntrospectionField is true when a root field is __schema or __type.
// onlyIntrospectionFields is true when hasIntrospectionField is true and all root selections
// are __schema, __type or __typename fields.
func (o *OperationKit) introspectionRootFields() (hasIntrospectionField, onlyIntrospectionFields bool) {
	operationDefinitionRef := ast.InvalidRef
	for i := range o.kit.doc.RootNodes {
		if o.kit.doc.RootNodes[i].Kind != ast.NodeKindOperationDefinition {
			continue
		}
		if operationDefinitionRef != ast.InvalidRef {
			return false, false
		}
		operationDefinitionRef = o.kit.doc.RootNodes[i].Ref
	}
	if operationDefinitionRef == ast.InvalidRef {
		return false, false
	}

	return o.operationIntrospectionRootFields(operationDefinitionRef)
}

// operationIntrospectionRootFields inspects the root selections of one operation definition.
// The results have the same meaning as in introspectionRootFields. Before normalization,
// it does not see fields in root fragments.
func (o *OperationKit) operationIntrospectionRootFields(operationDefinitionRef int) (hasIntrospectionField, onlyIntrospectionFields bool) {
	operationDef := o.kit.doc.OperationDefinitions[operationDefinitionRef]
	if operationDef.OperationType != ast.OperationTypeQuery || !operationDef.HasSelections {
		return false, false
	}

	selectionSet := o.kit.doc.SelectionSets[operationDef.SelectionSet]
	if len(selectionSet.SelectionRefs) == 0 {
		return false, false
	}

	onlyIntrospectionFields = true
	for _, selectionRef := range selectionSet.SelectionRefs {
		selection := o.kit.doc.Selections[selectionRef]
		if selection.Kind != ast.SelectionKindField {
			onlyIntrospectionFields = false
			continue
		}
		switch o.kit.doc.FieldNameUnsafeString(selection.Ref) {
		case schemaIntrospectionFieldName, typeIntrospectionFieldName:
			hasIntrospectionField = true
		case typenameIntrospectionFieldName:
		default:
			onlyIntrospectionFields = false
		}
	}

	return hasIntrospectionField, hasIntrospectionField && onlyIntrospectionFields
}

// isIntrospectionOperation reports whether the normalized operation is a pure introspection
// query. It must be called after NormalizeOperation.
func (o *OperationKit) isIntrospectionOperation() bool {
	if o.prepared != nil {
		return o.prepared.introspection
	}
	_, onlyIntrospectionFields := o.introspectionRootFields()
	return onlyIntrospectionFields
}

func (o *OperationKit) isOperationNameLengthLimitExceeded(operationName string) bool {
	if o.operationProcessor.operationNameLengthLimit == 0 {
		return false
	}
	return len(operationName) > o.operationProcessor.operationNameLengthLimit
}

// HTTP identification only needs the selected name and type. The parser
// belongs to one processor, so its limits are the same as on the first parse.
func (o *OperationKit) parseForNormalization() error {
	if o.parsedOperation.IsPersistedOperation || o.cache == nil || o.cache.normalizationCache == nil {
		return o.Parse()
	}
	o.deferIntermediateParse = true
	req := &o.parsedOperation.Request
	if req.OperationName == "" || len(req.Query)+len(req.OperationName) > 4096 {
		return o.Parse()
	}
	for i := range o.kit.recentParses {
		last := &o.kit.recentParses[i]
		if req.OperationName == last.name && req.Query == last.query {
			o.parsedOperation.Type = last.operationType
			o.reusedParse = true
			return nil
		}
	}
	if err := o.Parse(); err != nil {
		return err
	}
	o.rememberParse = len(o.kit.doc.Directives) == 0
	return nil
}

// Parse parses the operation, populates the document and set the operation type.
// UnmarshalOperationFromBody must be called before calling this method.
func (o *OperationKit) Parse() error {
	if p := o.prepared; p != nil {
		// There is no AST on a hit. Leave the new kit's document references unset.
		o.parsedOperation.Request.OperationName = p.name
		o.parsedOperation.Type = p.kind
		return nil
	}

	var (
		anonymousOperationCount         = 0
		anonymousOperationDefinitionRef = -1
	)

	if len(o.parsedOperation.Request.Query) == 0 {
		return &httpGraphqlError{
			message:    "empty request body",
			statusCode: http.StatusBadRequest,
		}
	}

	report := &operationreport.Report{}
	o.kit.doc.Input.ResetInputString(o.parsedOperation.Request.Query)
	if _, err := o.kit.parser.ParseWithLimits(o.operationProcessor.parserTokenizerLimits, o.kit.doc, report); err != nil {
		return &httpGraphqlError{
			message:    err.Error(),
			statusCode: http.StatusBadRequest,
		}
	}
	if report.HasErrors() {
		return &reportError{
			report: report,
		}
	}

	o.kit.numOperations = 0
	for i := range o.kit.doc.RootNodes {
		if o.kit.doc.RootNodes[i].Kind != ast.NodeKindOperationDefinition {
			continue
		}
		o.kit.numOperations++
		ref := o.kit.doc.RootNodes[i].Ref
		name := string(o.kit.doc.OperationDefinitionNameBytes(ref))

		if len(name) == 0 {
			anonymousOperationCount++
			if anonymousOperationDefinitionRef == -1 {
				anonymousOperationDefinitionRef = ref
			}
			continue
		}

		if o.isOperationNameLengthLimitExceeded(name) {
			return &httpGraphqlError{
				message: fmt.Sprintf("operation name of length %d exceeds max length of %d",
					len(name), o.operationProcessor.operationNameLengthLimit),
				statusCode: http.StatusBadRequest,
			}
		}

		if o.parsedOperation.Request.OperationName == "" {
			o.operationDefinitionRef = ref
			o.originalOperationNameRef = o.kit.doc.OperationDefinitions[ref].Name
			o.parsedOperation.Request.OperationName = name
			continue
		}
		if name == o.parsedOperation.Request.OperationName && o.operationDefinitionRef == -1 {
			o.operationDefinitionRef = ref
			o.originalOperationNameRef = o.kit.doc.OperationDefinitions[ref].Name
		}
	}

	if o.parsedOperation.Request.OperationName == "" && o.kit.numOperations > 1 {
		return &httpGraphqlError{
			message:    "operation name is required when multiple operations are defined",
			statusCode: http.StatusOK,
			kind:       errorKindInvalidOperationName,
		}
	}

	if o.parsedOperation.Request.OperationName != "" && o.kit.numOperations != 0 && o.operationDefinitionRef == -1 {
		return &httpGraphqlError{
			message:    fmt.Sprintf("operation with name '%s' not found", o.parsedOperation.Request.OperationName),
			statusCode: http.StatusOK,
			kind:       errorKindInvalidOperationName,
		}
	}

	if o.operationDefinitionRef == -1 {
		if anonymousOperationCount == 1 {
			o.operationDefinitionRef = anonymousOperationDefinitionRef
		} else if anonymousOperationCount > 1 {
			return &httpGraphqlError{
				message:    "operation name is required when multiple operations are defined",
				statusCode: http.StatusOK,
				kind:       errorKindInvalidOperationName,
			}
		} else {
			return &httpGraphqlError{
				message:    fmt.Sprintf("operation with name '%s' not found", o.parsedOperation.Request.OperationName),
				statusCode: http.StatusOK,
				kind:       errorKindInvalidOperationName,
			}
		}
	}

	switch o.kit.doc.OperationDefinitions[o.operationDefinitionRef].OperationType {
	case ast.OperationTypeQuery:
		o.parsedOperation.Type = "query"
	case ast.OperationTypeMutation:
		o.parsedOperation.Type = "mutation"
	case ast.OperationTypeSubscription:
		o.parsedOperation.Type = "subscription"
	default:
		return &httpGraphqlError{
			message:    "operation type not supported",
			statusCode: http.StatusOK,
		}
	}

	// Reject introspection early when it is disabled. NormalizeOperation checks again on the
	// normalized operation, which also covers root fragments and persisted operations.
	if !o.introspectionEnabled {
		if hasIntrospectionField, _ := o.operationIntrospectionRootFields(o.operationDefinitionRef); hasIntrospectionField {
			return errIntrospectionDisabled()
		}
	}

	// Mark only the selected definition for normalization.
	for ref := range o.kit.doc.OperationDefinitions {
		if bytes.Equal(o.kit.doc.OperationDefinitionNameBytes(ref), staticOperationName) {
			o.kit.doc.OperationDefinitions[ref].Name = o.kit.doc.Input.AppendInputBytes(otherOperationName)
		}
	}
	replaceOperationName := o.kit.doc.Input.AppendInputBytes(staticOperationName)
	o.kit.doc.OperationDefinitions[o.operationDefinitionRef].Name = replaceOperationName

	return nil
}

func (o *OperationKit) inlineArgumentsRunOptions() astnormalization.RunOptions {
	return astnormalization.RunOptions{
		SkipInlineArguments: o.parsedOperation.IsPersistedOperation && !o.kit.inlineArgumentsIncludePersisted,
	}
}

func (o *OperationKit) collectInlineArguments(result *astnormalization.NormalizationResult) {
	if result == nil || len(result.InlineArguments) == 0 {
		return
	}
	o.parsedOperation.InlineArguments = slices.Clone(result.InlineArguments)
}

// NormalizeOperation normalizes the operation. After normalization the normalized representation of the operation
// and variables is available. Also, the final operation ID is generated.
// When introspection is disabled, it rejects operations with a __schema or __type root field.
func (o *OperationKit) NormalizeOperation(clientName string, isApq bool) (cached bool, err error) {
	if o.prepared != nil {
		return o.restoreNormalization(), nil
	}
	if o.parsedOperation.IsPersistedOperation {
		cached, err = o.normalizePersistedOperation(clientName, isApq)
	} else {
		cached, err = o.normalizeNonPersistedOperation()
	}
	if err != nil {
		return cached, err
	}

	if !o.introspectionEnabled {
		if hasIntrospectionField, _ := o.introspectionRootFields(); hasIntrospectionField {
			return cached, errIntrospectionDisabled()
		}
	}

	return cached, nil
}

func errIntrospectionDisabled() *httpGraphqlError {
	return &httpGraphqlError{
		message:    "GraphQL introspection is disabled by Cosmo Router, but the query contained __schema or __type. To enable introspection, set introspection_enabled: true in the Router configuration",
		statusCode: http.StatusOK,
		kind:       errorKindNoIntrospection,
	}
}

type pendingNormalizationCacheEntry struct {
	key   uint64
	entry NormalizationCacheEntry
}

// commitNormalizationCacheEntry writes the pending normalization cache entry.
// Call it only after the operation passed validation.
func (o *OperationKit) commitNormalizationCacheEntry() {
	o.validated = true
	pending := o.pendingNormalizationCacheEntry
	o.pendingNormalizationCacheEntry = nil
	if pending == nil || o.cache == nil || o.cache.normalizationCache == nil {
		return
	}
	if o.cache.variablesNormalizationCache != nil && len(pending.entry.normalizedRepresentation) <= maxVariableProgramSize &&
		hasScalarLiterals(o.kit.doc) {
		pending.entry.variableProgram = new(atomic.Pointer[variableProgram])
	}
	o.cache.normalizationCache.Set(pending.key, pending.entry, 1)
}

func (o *OperationKit) normalizePersistedOperation(clientName string, isApq bool) (cached bool, err error) {
	if o.parsedOperation.NormalizedRepresentation != "" {
		// when dealing with APQ requests which have a TTL set, we need to renew the TTL
		if shouldRenew, skipIncludeNames := o.persistedOperationCacheKeyHasTtl(clientName, o.persistedOperationKeyHasName); shouldRenew {
			o.savePersistedOperationToCache(clientName, true, skipIncludeNames, o.persistedOperationKeyHasName)
		}
		// normalized operation was loaded from cache
		return true, nil
	}
	skipIncludeNames := o.conditionalsVariableNames()

	report := &operationreport.Report{}
	o.kit.doc.Input.Variables = o.parsedOperation.Request.Variables
	inlineArgsResult := o.kit.staticNormalizer.NormalizeNamedOperationWithResult(o.kit.doc, o.operationProcessor.executor.ClientSchema, staticOperationName, report, o.inlineArgumentsRunOptions())
	if report.HasErrors() {
		return false, &reportError{
			report: report,
		}
	}
	o.collectInlineArguments(inlineArgsResult)

	// Print the operation with the original operation name
	o.kit.doc.OperationDefinitions[o.operationDefinitionRef].Name = o.originalOperationNameRef
	err = o.kit.printer.Print(o.kit.doc, o.kit.normalizedOperation)
	if err != nil {
		return false, errors.WithStack(fmt.Errorf("normalizePersistedOperation failed printing operation: %w", err))
	}

	// Set the normalized representation
	o.parsedOperation.NormalizedRepresentation = o.kit.normalizedOperation.String()
	o.parsedOperation.Request.Variables = o.kit.doc.Input.Variables

	if o.cache != nil && o.cache.persistedOperationNormalizationCache != nil {
		o.savePersistedOperationToCache(clientName, isApq, skipIncludeNames, o.kit.numOperations > 1)
	}

	return false, nil
}

type NormalizationCacheEntry struct {
	variableProgram          *atomic.Pointer[variableProgram]
	normalizedRepresentation string
	operationType            string
	operationDefinitionRef   int
	inlineArguments          []astnormalization.InlineArgument

	removedSkipIncludeVariableNames []string
}

type VariablesNormalizationCacheEntry struct {
	// See ParsedOperation for the explanation of the fields below.
	normalizedRepresentation string
	id                       uint64

	// Keep the bytes used for variablesHash immutable. Parsed string
	// values can expose their backing storage to request modules.
	variables string

	// The uploadsMapping slice tracks file upload variables and how their paths change during
	// GraphQL operation normalization. This is specifically for handling the GraphQL multipart
	// request spec for file uploads.
	uploadsMapping []uploads.UploadPathMapping

	// reparse indicates whether the operation document needs to be reparsed from
	// its string representation when retrieved from the cache.
	reparse bool

	// variablesHash is the hash of the normalized variables, used as part of the
	// inbound singleflight deduplication key.
	variablesHash uint64
}

type RemapVariablesCacheEntry struct {
	// internalID is used as the cache key for validation, complexity and planner caches.
	internalID uint64

	normalizedRepresentation string

	// result of remapping
	remapVariables map[string]string
}

type ComplexityCacheEntry struct {
	OperationComplexity
	conditionalTree *conditionalComplexityTree
}

func (o *OperationKit) normalizeNonPersistedOperation() (cached bool, err error) {
	skipIncludeVariableNames := o.conditionalsVariableNames()
	cacheKey := o.normalizationCacheKey(skipIncludeVariableNames)
	if o.cache != nil && o.cache.normalizationCache != nil {
		entry, ok := o.cache.normalizationCache.Get(cacheKey)
		if ok {
			// Admit only on a hit so one-off operations cannot displace
			// repeat requests. Each parser owns at most 32 KiB of text.
			if o.rememberParse {
				req := &o.parsedOperation.Request
				o.kit.recentParses[o.kit.nextParse] = parseMemo{
					query:         strings.Clone(req.Query),
					name:          strings.Clone(req.OperationName),
					operationType: o.parsedOperation.Type,
				}
				o.kit.nextParse = (o.kit.nextParse + 1) % len(o.kit.recentParses)
			}
			o.parsedOperation.NormalizedRepresentation = entry.normalizedRepresentation
			o.parsedOperation.Type = entry.operationType
			o.parsedOperation.NormalizationCacheHit = true
			o.variableProgram = entry.variableProgram
			o.parsedOperation.InlineArguments = entry.inlineArguments

			// Variables are not cached, so the skip/include variables that normalization
			// removed have to be stripped from the request variables on every hit. Dual-use
			// variables are still declared in the cached operation and must be kept.
			for _, varName := range entry.removedSkipIncludeVariableNames {
				o.parsedOperation.Request.Variables = jsonparser.Delete(o.parsedOperation.Request.Variables, varName)
			}

			err = o.setIntermediateDoc()
			if err != nil {
				return false, err
			}
			return true, nil
		}
	}

	// The normalization entry can be evicted independently of the parser.
	if o.reusedParse {
		if err := o.Parse(); err != nil {
			return false, err
		}
	}

	// normalize the operation
	report := &operationreport.Report{}
	o.kit.doc.Input.Variables = o.parsedOperation.Request.Variables
	inlineArgsResult := o.kit.staticNormalizer.NormalizeNamedOperationWithResult(o.kit.doc, o.operationProcessor.executor.ClientSchema, staticOperationName, report, o.inlineArgumentsRunOptions())
	if report.HasErrors() {
		return false, &reportError{
			report: report,
		}
	}
	o.collectInlineArguments(inlineArgsResult)

	// Normalization removed skip/include variables from the operation and variables. For example,
	//
	//   query q($a: Boolean, o: $other) {
	//     a @include(if: $a)
	//     b(b: $other)
	//   }
	//   variables: {"a": true, "other": "yyy"}
	//
	// was normalized to such a form:
	//
	//   query q(other: $other) {
	//     a
	//     b(b: $other)
	//   }
	//   variables: {"other": "yyy"}
	//
	// We have to set variables to the normalized variables.
	o.parsedOperation.Request.Variables = o.kit.doc.Input.Variables

	// Print the operation with the original operation name
	o.kit.doc.OperationDefinitions[o.operationDefinitionRef].Name = o.originalOperationNameRef
	err = o.kit.printer.Print(o.kit.doc, o.kit.normalizedOperation)
	if err != nil {
		return false, errors.WithStack(fmt.Errorf("normalizeNonPersistedOperation (uncached) failed printing operation: %w", err))
	}

	o.parsedOperation.NormalizedRepresentation = o.kit.normalizedOperation.String()

	if o.cache != nil && o.cache.normalizationCache != nil {
		// A skip/include variable that is no longer declared in the normalized operation
		// was removed by the normalizer, along with its value. In conditional-planning
		// mode directives and variables remain symbolic in the AST, so none are stripped.
		var removedSkipIncludeVariableNames []string
		if !o.operationProcessor.parseKitOptions.enableConditionalPlanning {
			for _, varName := range skipIncludeVariableNames {
				if !o.kit.doc.OperationDefinitionHasVariableDefinition(o.operationDefinitionRef, varName) {
					removedSkipIncludeVariableNames = append(removedSkipIncludeVariableNames, varName)
				}
			}
		}

		// Do not cache variables because we allow different values of variables
		// for the same normalized entry cache.
		entry := NormalizationCacheEntry{
			normalizedRepresentation:        o.parsedOperation.NormalizedRepresentation,
			operationType:                   o.parsedOperation.Type,
			inlineArguments:                 o.parsedOperation.InlineArguments,
			removedSkipIncludeVariableNames: removedSkipIncludeVariableNames,
		}
		// The entry is written by ValidateOperation, after validation passes.
		o.pendingNormalizationCacheEntry = &pendingNormalizationCacheEntry{key: cacheKey, entry: entry}
	}

	return false, nil
}

// setAndParseOperationDoc parses the normalized representation restored from an
// operation cache. The original document already passed the parser limits in Parse.
// Normalization inlines fragment spreads, so the normalized representation can exceed
// those limits; applying them again here would reject an operation that was accepted
// on its first request.
func (o *OperationKit) setAndParseOperationDoc() error {
	o.kit.doc.Reset()
	o.kit.doc.Input.ResetInputString(o.parsedOperation.NormalizedRepresentation)
	o.kit.doc.Input.Variables = o.parsedOperation.Request.Variables
	report := &operationreport.Report{}
	o.kit.parser.Parse(o.kit.doc, report)
	if report.HasErrors() {
		return &reportError{
			report: report,
		}
	}
	// Cached text contains only the selected operation, even when it
	// was the second or a later definition in the source document.
	o.operationDefinitionRef = 0
	o.pendingParse = false
	return nil
}

// Cache lookups and scalar extraction only need the text and variables.
// A remap hit replaces this document before any visitor needs it.
func (o *OperationKit) setIntermediateDoc() error {
	if !o.deferIntermediateParse || !o.parsedOperation.NormalizationCacheHit {
		return o.setAndParseOperationDoc()
	}
	o.kit.doc.Input.Variables = o.parsedOperation.Request.Variables
	o.pendingParse = true
	return nil
}

func (o *OperationKit) ensureParsed() error {
	if o.pendingParse {
		return o.setAndParseOperationDoc()
	}
	return nil
}

func (o *OperationKit) normalizeVariablesCacheKey() uint64 {
	if o.operationProcessor.parseKitOptions.enableConditionalPlanning {
		_, _ = o.kit.keyGen.Write([]byte{executionModeFingerprint(true, o.operationProcessor.parseKitOptions.enableDefer)})
	}
	_, _ = o.kit.keyGen.Write(o.kit.doc.Input.Variables)
	_, _ = o.kit.keyGen.WriteString(o.parsedOperation.NormalizedRepresentation)

	sum := o.kit.keyGen.Sum64()
	o.kit.keyGen.Reset()
	return sum
}

// NormalizeVariables normalizes variables and returns a slice of upload mappings
// if any of them were present in a query.
// If normalized values were found in the cache, it skips normalization and returns the caching set to true.
// If an error is returned, then caching is set to false.
func (o *OperationKit) NormalizeVariables() (cached bool, mapping []uploads.UploadPathMapping, err error) {
	cacheKey := o.normalizeVariablesCacheKey()
	op := o.parsedOperation
	input := o.kit.doc.Input.Variables
	var buildProgram bool
	if o.cache != nil && o.cache.variablesNormalizationCache != nil {
		if entry, ok := o.cache.variablesNormalizationCache.Get(cacheKey); ok {
			op.NormalizedRepresentation = entry.normalizedRepresentation
			op.ID = entry.id
			op.Request.Variables = []byte(entry.variables)
			// Restore VariablesHash from cache — without this, all cache-hit requests get
			// VariablesHash=0, causing inbound singleflight key collisions across different variables.
			op.VariablesHash = entry.variablesHash
			o.kit.doc.Input.Variables = op.Request.Variables
			if entry.reparse && o.prepared == nil {
				if err = o.setIntermediateDoc(); err != nil {
					return false, nil, err
				}
			}
			return true, entry.uploadsMapping, nil
		}

		// The value-specific cache missed. Replaying a validated operation
		// still counts as a miss and fills the same cache entry.
		if o.validated && o.variableProgram != nil {
			if program := o.variableProgram.Load(); program == nil {
				buildProgram = true
			} else if vars := program.apply(input); vars != nil {
				op.NormalizedRepresentation = program.normalized
				op.ID = program.id
				op.Request.Variables = vars
				if err := o.setIntermediateDoc(); err != nil {
					return false, nil, err
				}
				o.computeVariablesHash()
				o.cacheNormalizedVariables(cacheKey, nil, true)
				return false, nil, nil
			}
		}
	}
	if p := o.prepared; p != nil {
		op.ID = p.id
		if p.hasConstants {
			op.NormalizedRepresentation = p.extracted
			op.Request.Variables = p.withConstants(op.Request.Variables)
			o.kit.doc.Input.Variables = op.Request.Variables
		}
		o.computeVariablesHash()
		o.cacheNormalizedVariables(cacheKey, nil, p.hasConstants)
		return false, nil, nil
	}

	if err := o.ensureParsed(); err != nil {
		return false, nil, err
	}
	firstGenerated := len(o.kit.doc.VariableDefinitions)
	_, _ = o.kit.keyGen.Write(o.kit.doc.Input.Variables)
	variablesBefore := o.kit.keyGen.Sum64()
	o.kit.keyGen.Reset()

	_, _ = o.kit.keyGen.Write(o.kit.doc.Input.RawBytes)
	operationRawBytesBefore := o.kit.keyGen.Sum64()
	o.kit.keyGen.Reset()

	report := &operationreport.Report{}
	uploadsMapping := o.kit.variablesNormalizer.NormalizeOperation(o.kit.doc, o.operationProcessor.executor.ClientSchema, report)
	// The normalizer accumulates upload paths, including on partial walks.
	// Keep them with this request and its cache entry, never the next kit user.
	if len(uploadsMapping) != 0 || report.HasErrors() {
		o.kit.variablesNormalizer = astnormalization.NewVariablesNormalizer()
	}
	if report.HasErrors() {
		return false, nil, &reportError{report: report}
	}

	// Print the operation without the operation name to get the pure normalized form
	// Afterward we can calculate the operation ID that is used as a stable identifier for analytics

	o.kit.normalizedOperation.Reset()
	// store the original name of the operation
	nameRef := o.kit.doc.OperationDefinitions[o.operationDefinitionRef].Name

	staticNameRef := o.kit.doc.Input.AppendInputBytes([]byte(""))
	o.kit.doc.OperationDefinitions[o.operationDefinitionRef].Name = staticNameRef

	err = o.kit.printer.Print(o.kit.doc, o.kit.normalizedOperation)
	if err != nil {
		return false, nil, err
	}
	// Reset the doc with the original name
	o.kit.doc.OperationDefinitions[o.operationDefinitionRef].Name = nameRef

	_, err = o.kit.keyGen.Write(o.kit.normalizedOperation.Bytes())
	if err != nil {
		return false, nil, err
	}
	o.parsedOperation.ID = o.kit.keyGen.Sum64()
	o.kit.keyGen.Reset()
	o.computeVariablesHash()

	_, _ = o.kit.keyGen.Write(o.kit.doc.Input.RawBytes)
	operationRawBytesAfter := o.kit.keyGen.Sum64()
	o.kit.keyGen.Reset()

	// If the normalized form of the operation didn't change, we don't need to print it again
	if o.parsedOperation.VariablesHash == variablesBefore && operationRawBytesAfter == operationRawBytesBefore {
		o.cacheNormalizedVariables(cacheKey, uploadsMapping, false)
		return false, uploadsMapping, nil
	}

	o.kit.normalizedOperation.Reset()

	err = o.kit.printer.Print(o.kit.doc, o.kit.normalizedOperation)
	if err != nil {
		return false, nil, err
	}

	o.parsedOperation.NormalizedRepresentation = o.kit.normalizedOperation.String()
	o.parsedOperation.Request.Variables = o.kit.doc.Input.Variables

	if buildProgram && len(uploadsMapping) == 0 {
		o.publishVariableProgram(firstGenerated, input)
	}
	o.cacheNormalizedVariables(cacheKey, uploadsMapping, true)
	return false, uploadsMapping, nil
}

func (o *OperationKit) cacheNormalizedVariables(key uint64, mapping []uploads.UploadPathMapping, reparse bool) {
	if o.cache == nil || o.cache.variablesNormalizationCache == nil {
		return
	}
	op := o.parsedOperation
	o.cache.variablesNormalizationCache.Set(key, VariablesNormalizationCacheEntry{
		uploadsMapping:           mapping,
		id:                       op.ID,
		normalizedRepresentation: op.NormalizedRepresentation,
		variables:                string(o.kit.doc.Input.Variables),
		reparse:                  reparse,
		variablesHash:            op.VariablesHash,
	}, 1)
}

func (o *OperationKit) remapVariablesCacheKey(disabled bool) uint64 {
	if o.operationProcessor.parseKitOptions.enableConditionalPlanning {
		_, _ = o.kit.keyGen.Write([]byte{executionModeFingerprint(true, o.operationProcessor.parseKitOptions.enableDefer)})
	}
	_, _ = o.kit.keyGen.WriteString(o.parsedOperation.NormalizedRepresentation)
	if disabled {
		_, _ = o.kit.keyGen.WriteString("t")
	} else {
		_, _ = o.kit.keyGen.WriteString("f")
	}
	sum := o.kit.keyGen.Sum64()
	o.kit.keyGen.Reset()
	return sum
}

// RemapVariables updates and sorts variable names to have them in a predictable order.
func (o *OperationKit) RemapVariables(disabled bool) (cached bool, err error) {
	cacheKey := o.remapVariablesCacheKey(disabled)
	if p := o.prepared; p != nil {
		o.parsedOperation.NormalizedRepresentation = p.remapped.normalizedRepresentation
		o.parsedOperation.InternalID = p.remapped.internalID
		o.parsedOperation.RemapVariables = p.remapped.remapVariables
		return reuseEntry(o.cache.remapVariablesCache, cacheKey, p.remapped), nil
	}
	if o.cache != nil && o.cache.remapVariablesCache != nil {
		entry, ok := o.cache.remapVariablesCache.Get(cacheKey)
		if ok {
			o.parsedOperation.NormalizedRepresentation = entry.normalizedRepresentation
			o.parsedOperation.InternalID = entry.internalID
			o.parsedOperation.RemapVariables = entry.remapVariables

			if err := o.setAndParseOperationDoc(); err != nil {
				return false, err
			}

			return true, nil
		}
	}

	if err := o.ensureParsed(); err != nil {
		return false, err
	}
	report := &operationreport.Report{}

	// even if the variables are disabled, we still need to execute rest of the method,
	// as it generates InternalID for the operation, which is used as planner cache key
	if !disabled {
		variablesMap := o.kit.variablesRemapper.NormalizeOperation(o.kit.doc, o.operationProcessor.executor.ClientSchema, report)
		if report.HasErrors() {
			return false, &reportError{report: report}
		}
		o.parsedOperation.RemapVariables = variablesMap
	}

	// Print the operation without the operation name to get the pure normalized form
	// Afterward we can calculate the operation ID that is used as a stable identifier for analytics

	o.kit.normalizedOperation.Reset()
	// store the original name of the operation
	nameRef := o.kit.doc.OperationDefinitions[o.operationDefinitionRef].Name

	staticNameRef := o.kit.doc.Input.AppendInputBytes([]byte(""))
	o.kit.doc.OperationDefinitions[o.operationDefinitionRef].Name = staticNameRef

	err = o.kit.printer.Print(o.kit.doc, o.kit.normalizedOperation)
	if err != nil {
		return false, errors.WithStack(fmt.Errorf("RemapVariables failed generating operation hash: %w", err))
	}
	// Reset the doc with the original name
	o.kit.doc.OperationDefinitions[o.operationDefinitionRef].Name = nameRef

	_, err = o.kit.keyGen.Write(o.kit.normalizedOperation.Bytes())
	if err != nil {
		return false, err
	}
	// Generate the operation ID
	o.parsedOperation.InternalID = o.kit.keyGen.Sum64()
	o.kit.keyGen.Reset()

	o.kit.normalizedOperation.Reset()
	err = o.kit.printer.Print(o.kit.doc, o.kit.normalizedOperation)
	if err != nil {
		return false, err
	}

	o.parsedOperation.NormalizedRepresentation = o.kit.normalizedOperation.String()

	if o.cache != nil && o.cache.remapVariablesCache != nil {
		entry := RemapVariablesCacheEntry{
			internalID:               o.parsedOperation.InternalID,
			normalizedRepresentation: o.parsedOperation.NormalizedRepresentation,
			remapVariables:           o.parsedOperation.RemapVariables,
		}
		o.cache.remapVariablesCache.Set(cacheKey, entry, 1)
	}

	return false, nil
}

func (o *OperationKit) loadPersistedOperationFromCache(clientName string) (ok bool, includeOpName bool, err error) {

	if o.cache == nil || o.cache.persistedOperationNormalizationCache == nil {
		return false, false, nil
	}

	cacheKey, ok := o.loadPersistedOperationCacheKey(clientName, false)
	if !ok {
		_, _ = o.cache.persistedOperationNormalizationCache.Get(0) // register cache miss
		return false, false, nil
	}

	entry, ok := o.cache.persistedOperationNormalizationCache.Get(cacheKey)
	if ok {
		return true, false, o.handleFoundPersistedOperationEntry(entry)
	}

	if o.parsedOperation.Request.OperationName == "" {
		return false, false, nil
	}

	if namedCacheKey, namedOk := o.loadPersistedOperationCacheKey(clientName, true); namedOk {
		if namedEntry, ok := o.cache.persistedOperationNormalizationCache.Get(namedCacheKey); ok {
			return true, true, o.handleFoundPersistedOperationEntry(namedEntry)
		}
	}

	return false, false, nil
}

func (o *OperationKit) handleFoundPersistedOperationEntry(entry NormalizationCacheEntry) error {
	o.parsedOperation.PersistedOperationCacheHit = true
	// we need to mark operation as persisted when it was called by query body
	// otherwise in case it was already cached we will try to normalize an empty document
	// as we skip parse for the cached persisted operations
	o.parsedOperation.IsPersistedOperation = true
	o.parsedOperation.NormalizationCacheHit = true
	o.parsedOperation.NormalizedRepresentation = entry.normalizedRepresentation
	o.parsedOperation.Type = entry.operationType
	o.parsedOperation.InlineArguments = entry.inlineArguments
	err := o.setAndParseOperationDoc()
	if err != nil {
		return err
	}
	// Set the operation name
	name := strings.Clone(o.kit.doc.OperationDefinitionNameString(o.operationDefinitionRef))
	// The key of a document with one operation has no operation name, so a wrong name finds it too.
	if requested := o.parsedOperation.Request.OperationName; requested != "" && requested != name {
		return &httpGraphqlError{
			message:    fmt.Sprintf("operation with name '%s' not found", requested),
			statusCode: http.StatusOK,
			kind:       errorKindInvalidOperationName,
		}
	}
	if name == "" {
		return nil
	}
	o.parsedOperation.Request.OperationName = name
	o.originalOperationNameRef = o.kit.doc.OperationDefinitions[o.operationDefinitionRef].Name
	return nil
}

func (o *OperationKit) jsonIsNull(variables []byte) bool {
	if variables == nil {
		return true
	}
	if len(variables) == 4 && unsafebytes.BytesToString(variables) == "null" {
		return true
	}
	value, err := fastjson.ParseBytes(variables)
	if err != nil {
		return false
	}
	return value.Type() == fastjson.TypeNull
}

func (o *OperationKit) persistedOperationCacheKeyHasTtl(clientName string, includeOperationName bool) (bool, []string) {
	if o.cache == nil || o.cache.persistedOperationVariableNames == nil || o.parsedOperation.GraphQLRequestExtensions.PersistedQuery.Sha256Hash == "" {
		return false, nil
	}

	entry, present := o.loadPersistedOperationVariableNames(clientName)
	if !present || entry.manifestRevision != o.manifestRevision() {
		return false, nil
	}
	variableNames := entry.names
	cacheKey := o.generatePersistedOperationCacheKey(clientName, variableNames, includeOperationName)

	ttl, ok := o.cache.persistedOperationNormalizationCache.GetTTL(cacheKey)
	return ok && ttl > 0, variableNames
}

func (o *OperationKit) savePersistedOperationToCache(clientName string, isApq bool, skipIncludeVariableNames []string, includeOperationName bool) {
	cacheKey := o.generatePersistedOperationCacheKey(clientName, skipIncludeVariableNames, includeOperationName)
	entry := NormalizationCacheEntry{
		normalizedRepresentation: o.parsedOperation.NormalizedRepresentation,
		operationType:            o.parsedOperation.Type,
		operationDefinitionRef:   o.operationDefinitionRef,
		inlineArguments:          o.parsedOperation.InlineArguments,
	}

	if isApq {
		ttl := o.cache.automaticPersistedOperationCacheTtl
		ttlD := time.Duration(ttl) * time.Second
		o.cache.persistedOperationNormalizationCache.SetWithTTL(cacheKey, entry, 1, ttlD)
	} else {
		o.cache.persistedOperationNormalizationCache.Set(cacheKey, entry, 1)
	}

	// This should be the final step to confirm the operation was successfully handled. We rely on this in isPersistedOperationAlreadyCached.
	var buf [persistedOperationKeyBufferSize]byte
	identity := o.appendPersistedOperationIdentity(buf[:0], clientName)
	o.cache.persistedOperationVariableNamesLock.Lock()
	o.cache.persistedOperationVariableNames[string(identity)] = persistedOperationVariableNames{
		manifestRevision: o.manifestRevision(),
		names:            skipIncludeVariableNames,
	}
	o.cache.persistedOperationVariableNamesLock.Unlock()
}

func (o *OperationKit) loadPersistedOperationCacheKey(clientName string, includeOperationName bool) (key uint64, ok bool) {
	entry, present := o.loadPersistedOperationVariableNames(clientName)
	// A reused ID can have different @skip/@include variables after a reload.
	// An in-flight request may have written metadata from another revision, so
	// only use variable names that match this request's captured manifest.
	var variableNames []string
	if present && entry.manifestRevision == o.manifestRevision() {
		variableNames = entry.names
	}
	key = o.generatePersistedOperationCacheKey(clientName, variableNames, includeOperationName)
	return key, true
}

func (o *OperationKit) manifestRevision() string {
	if o.persistedOperationManifest == nil {
		return ""
	}
	return o.persistedOperationManifest.Revision
}

// persistedOperationKeyBufferSize fits a manifest revision, a maximum-length custom
// ID and typical client and operation names, so building keys doesn't allocate.
const persistedOperationKeyBufferSize = 512

func (o *OperationKit) loadPersistedOperationVariableNames(clientName string) (persistedOperationVariableNames, bool) {
	var buf [persistedOperationKeyBufferSize]byte
	identity := o.appendPersistedOperationIdentity(buf[:0], clientName)
	o.cache.persistedOperationVariableNamesLock.RLock()
	entry, present := o.cache.persistedOperationVariableNames[string(identity)]
	o.cache.persistedOperationVariableNamesLock.RUnlock()
	return entry, present
}

// Keep one metadata entry per scoped ID; its revision is checked before reuse.
// Each component is length-prefixed so bytes can't shift between the ID and the
// components written around it in the normalization cache key.
func (o *OperationKit) appendPersistedOperationIdentity(dst []byte, clientName string) []byte {
	id := o.parsedOperation.GraphQLRequestExtensions.PersistedQuery.Sha256Hash
	if o.persistedOperationManifest != nil {
		// Manifest operations are graph-wide, so their identity excludes clientName.
		// The normalization cache key adds the captured manifest revision separately.
		return appendLengthPrefixed(dst, id)
	}
	// Without a manifest, operations are per-client.
	dst = appendLengthPrefixed(dst, clientName)
	return appendLengthPrefixed(dst, id)
}

func (o *OperationKit) generatePersistedOperationCacheKey(clientName string, skipIncludeVariableNames []string, includeOperationName bool) uint64 {
	name := ""
	if includeOperationName {
		name = o.parsedOperation.Request.OperationName
	}
	var buf [persistedOperationKeyBufferSize]byte
	key := appendLengthPrefixed(buf[:0], o.manifestRevision())
	key = o.appendPersistedOperationIdentity(key, clientName)
	key = appendLengthPrefixed(key, name)
	_, _ = o.kit.keyGen.Write(key)
	if o.operationProcessor.parseKitOptions.enableConditionalPlanning {
		_, _ = o.kit.keyGen.Write([]byte{executionModeFingerprint(true, o.operationProcessor.parseKitOptions.enableDefer)})
	}
	o.writeSkipIncludeCacheKeyToKeyGen(skipIncludeVariableNames)
	sum := o.kit.keyGen.Sum64()
	o.kit.keyGen.Reset()
	return sum
}

func (o *OperationKit) normalizationCacheKey(skipIncludeVariableNames []string) uint64 {
	if o.operationProcessor.parseKitOptions.enableConditionalPlanning {
		_, _ = o.kit.keyGen.Write([]byte{executionModeFingerprint(true, o.operationProcessor.parseKitOptions.enableDefer)})
	}
	req := &o.parsedOperation.Request
	if o.operationProcessor.parseKitOptions.validateInlineArguments.Enabled() {
		// The entry has the positions of arguments in the text.
		o.kit.keyText = append(o.kit.keyText[:0], req.Query...)
	} else {
		o.kit.keyText = appendQueryTokens(o.kit.keyText[:0], req.Query)
	}
	// Keep the query, the selected operation name and conditional markers distinct.
	var lengths [16]byte
	binary.LittleEndian.PutUint64(lengths[:8], uint64(len(o.kit.keyText)))
	binary.LittleEndian.PutUint64(lengths[8:], uint64(len(req.OperationName)))
	_, _ = o.kit.keyGen.Write(lengths[:])
	_, _ = o.kit.keyGen.Write(o.kit.keyText)
	_, _ = o.kit.keyGen.WriteString(req.OperationName)
	o.writeSkipIncludeCacheKeyToKeyGen(skipIncludeVariableNames)
	sum := o.kit.keyGen.Sum64()
	o.kit.keyGen.Reset()
	return sum
}

// appendQueryTokens appends the query with a single space for each run of comments, commas and
// white space. The rest of a query with a string is copied, because these are content there.
func appendQueryTokens(dst []byte, query string) []byte {
	start := 0
	for i := 0; i < len(query); {
		switch query[i] {
		case '"':
			return append(dst, query[start:]...)
		case ' ', '\t', '\r', '\n', ',', '#':
		default:
			i++
			continue
		}
		dst = append(append(dst, query[start:i]...), ' ')
		for i < len(query) && strings.IndexByte(" \t\r\n,#", query[i]) >= 0 {
			if query[i] != '#' {
				i++
				continue
			}
			end := strings.IndexAny(query[i:], "\r\n\x00")
			if end < 0 {
				return dst
			}
			if query[i+end] == 0 {
				// The parser ends a comment at a null byte.
				return append(dst, query[i:]...)
			}
			i += end
		}
		start = i
	}
	return append(dst, query[start:]...)
}

func (o *OperationKit) writeSkipIncludeCacheKeyToKeyGen(skipIncludeVariableNames []string) {
	if len(skipIncludeVariableNames) != 0 && o.preparedVariables != "" && o.parsedOperation.Variables == nil {
		// A prepared body skips the decoder. Read the cached text, because a module can
		// edit the variables of the request before normalization.
		o.parsedOperation.Variables = fastjson.MustParse(o.preparedVariables).GetObject()
	}
	for i := range skipIncludeVariableNames {
		value := o.parsedOperation.Variables.Get(skipIncludeVariableNames[i])
		if value == nil {
			_, _ = o.kit.keyGen.WriteString("x")
			continue
		}
		switch value.Type() {
		case fastjson.TypeTrue:
			_, _ = o.kit.keyGen.WriteString("t")
		case fastjson.TypeFalse:
			_, _ = o.kit.keyGen.WriteString("f")
		default:
			_, _ = o.kit.keyGen.WriteString("x")
		}
	}
}

// operationValidationCacheKey returns the cache key used for the operation
// (schema) validation result. It is keyed on the pre-extraction normalized
// representation, which is deterministic for a given operation and independent
// of the concrete variable values, so the cached validity is safe to reuse.
func (o *OperationKit) operationValidationCacheKey() uint64 {
	if o.operationProcessor.parseKitOptions.enableConditionalPlanning {
		_, _ = o.kit.keyGen.Write([]byte{executionModeFingerprint(true, o.operationProcessor.parseKitOptions.enableDefer)})
	}
	_, _ = o.kit.keyGen.WriteString(o.parsedOperation.NormalizedRepresentation)
	sum := o.kit.keyGen.Sum64()
	o.kit.keyGen.Reset()
	return sum
}

// ValidateOperation runs full schema validation of the operation against the
// client schema.
//
// It MUST run on the pre-extraction document, i.e. after NormalizeOperation but
// before NormalizeVariables. Variable extraction serializes inline argument
// literals into JSON variables which erases their GraphQL type: an enum literal
// such as `hello` becomes the JSON string "hello" and would then wrongly
// satisfy a String argument. Validating before extraction lets the
// ValuesOfCorrectType rule reject such literals.
func (o *OperationKit) ValidateOperation() (cacheHit bool, err error) {
	if o.prepared != nil {
		return reuseEntry(o.cache.validationCache, o.operationValidationCacheKey(), true), nil
	}
	var cacheKey uint64
	useCache := o.cache != nil && o.cache.validationCache != nil
	if useCache {
		cacheKey = o.operationValidationCacheKey()
		valid, ok := o.cache.validationCache.Get(cacheKey)
		if ok {
			cacheHit = true
			if valid {
				o.commitNormalizationCacheEntry()
				return cacheHit, nil
			}
		}
	}
	if err := o.ensureParsed(); err != nil {
		return cacheHit, err
	}
	report := &operationreport.Report{}
	o.kit.operationValidator.Validate(o.kit.doc, o.operationProcessor.executor.ClientSchema, report)
	if useCache {
		o.cache.validationCache.Set(cacheKey, !report.HasErrors(), 1)
	}
	if report.HasErrors() {
		o.pendingNormalizationCacheEntry = nil
		return cacheHit, &reportError{
			report: report,
		}
	}
	o.commitNormalizationCacheEntry()
	return cacheHit, nil
}

// ValidateOperationVariables validates the operation variables. Schema validation
// of the operation itself is performed separately by ValidateOperation, before
// variable extraction.
func (o *OperationKit) ValidateOperationVariables(skipLoader bool, remapVariables map[string]string, apolloCompatibilityFlags *config.ApolloCompatibilityFlags) error {
	if skipLoader {
		// in case we're skipping the loader, it means that we won't execute the operation
		// this means that we don't need to validate the variables as they are not used
		// this is useful to return a query plan without having to provide variables
		return nil
	}
	validate := o.kit.variablesValidator.ValidateWithRemap
	if o.validated {
		validate = o.kit.variablesValidator.ValidateNormalizedWithRemap
	}
	err := validate(o.kit.doc, o.operationProcessor.executor.ClientSchema, o.kit.doc.Input.Variables, remapVariables)
	if err != nil {
		var invalidVarErr *variablesvalidation.InvalidVariableError
		if errors.As(err, &invalidVarErr) {
			graphqlErr := &httpGraphqlError{
				extensionCode: invalidVarErr.ExtensionCode,
				message:       invalidVarErr.Error(),
				statusCode:    http.StatusOK,
				kind:          errorKindInvalidVariables,
			}
			if apolloCompatibilityFlags != nil && apolloCompatibilityFlags.ReplaceValidationErrorStatus.Enabled {
				graphqlErr.statusCode = http.StatusBadRequest
			}
			return graphqlErr
		}
		return &httpGraphqlError{
			message:    err.Error(),
			statusCode: http.StatusOK,
			kind:       errorKindInvalidVariables,
		}
	}
	return nil
}

// ValidateQueryComplexity validates that the query complexity is within the limits set in the configuration
func (o *OperationKit) ValidateQueryComplexity() (ok bool, cacheEntry OperationComplexity, err error) {
	if o.operationProcessor.complexityLimits == nil {
		return true, OperationComplexity{}, nil
	}
	var varsView resolve.VariablesView
	if o.operationProcessor.parseKitOptions.enableConditionalPlanning && o.parsedOperation != nil && o.parsedOperation.Variables != nil {
		if parsed, parseErr := fastjson.ParseBytes(o.parsedOperation.Variables.MarshalTo(nil)); parseErr == nil {
			varsView = resolve.NewVariablesView(parsed, o.parsedOperation.RemapVariables)
		}
	}
	return o.ValidateQueryComplexityWithOptions(false, varsView)
}

// ValidateQueryComplexityWithOptions validates query complexity, evaluating
// active-only selections when conditional-planning mode is enabled. During
// skipLoader (cache warmup / plan-only) it compiles and caches the conditional
// complexity tree without rejecting on hypothetical all-true bounds.
func (o *OperationKit) ValidateQueryComplexityWithOptions(skipLoader bool, varsView resolve.VariablesView) (ok bool, result OperationComplexity, err error) {
	limits := o.operationProcessor.complexityLimits
	if limits == nil {
		return true, OperationComplexity{}, nil
	}

	if o.operationProcessor.parseKitOptions.enableConditionalPlanning {
		cacheKey := mixModeIntoHash(o.parsedOperation.InternalID, true, o.operationProcessor.parseKitOptions.enableDefer)
		var tree *conditionalComplexityTree
		var cacheHit bool
		if o.cache != nil && o.cache.complexityCache != nil {
			if cachedEntry, found := o.cache.complexityCache.Get(cacheKey); found && cachedEntry.conditionalTree != nil {
				tree = cachedEntry.conditionalTree
				cacheHit = true
			}
		}
		if tree == nil {
			var buildErr error
			tree, buildErr = buildConditionalComplexityTree(o.kit.doc, limits.IgnoreIntrospection)
			if buildErr != nil {
				return false, OperationComplexity{}, &httpGraphqlError{
					message:    buildErr.Error(),
					statusCode: http.StatusBadRequest,
				}
			}
			if o.cache != nil && o.cache.complexityCache != nil {
				o.cache.complexityCache.Set(cacheKey, ComplexityCacheEntry{conditionalTree: tree}, 1)
			}
		}
		if skipLoader {
			return cacheHit, OperationComplexity{}, nil
		}
		evaluated, evalErr := tree.evaluate(varsView)
		if evalErr != nil {
			return cacheHit, OperationComplexity{}, &httpGraphqlError{
				message:    evalErr.Error(),
				statusCode: http.StatusOK,
				kind:       errorKindInvalidVariables,
			}
		}
		if limits.Mode == config.ComplexityLimitsModeMeasure {
			return cacheHit, evaluated, nil
		}
		return cacheHit, evaluated, o.runComplexityComparisons(limits, evaluated, o.parsedOperation.IsPersistedOperation)
	}

	if o.cache != nil && o.cache.complexityCache != nil {
		if cachedComplexity, found := o.cache.complexityCache.Get(o.parsedOperation.InternalID); found {
			if limits.Mode == config.ComplexityLimitsModeMeasure {
				return true, cachedComplexity.OperationComplexity, nil
			}
			return true, cachedComplexity.OperationComplexity, o.runComplexityComparisons(limits, cachedComplexity.OperationComplexity, o.parsedOperation.IsPersistedOperation)
		}
	}

	cacheResult := estimateOperationComplexity(o.kit.doc, o.operationProcessor.executor.ClientSchema, limits.IgnoreIntrospection)

	if o.cache != nil && o.cache.complexityCache != nil {
		o.cache.complexityCache.Set(o.parsedOperation.InternalID, ComplexityCacheEntry{OperationComplexity: cacheResult}, 1)
	}

	if limits.Mode == config.ComplexityLimitsModeMeasure {
		return false, cacheResult, nil
	}

	return false, cacheResult, o.runComplexityComparisons(limits, cacheResult, o.parsedOperation.IsPersistedOperation)
}

// estimateOperationComplexity measures a normalized operation against the client schema.
// A root field selected under an alias counts as a root field alias, not as a root field.
func estimateOperationComplexity(operation, clientSchema *ast.Document, ignoreIntrospection bool) OperationComplexity {
	report := operationreport.Report{}
	estimator := operation_complexity.NewOperationComplexityEstimator(ignoreIntrospection)
	globalComplexity, rootFieldStats := estimator.Do(operation, clientSchema, &report)
	complexity := OperationComplexity{
		Depth:       globalComplexity.Depth,
		TotalFields: globalComplexity.FieldCount,
	}
	for _, entry := range rootFieldStats {
		if entry.Alias == "" {
			complexity.RootFields += 1
		} else {
			complexity.RootFieldAliases += 1
		}
	}
	return complexity
}

func (o *OperationKit) runComplexityComparisons(complexityLimitConfig *config.ComplexityLimits, cachedComplexity OperationComplexity, isPersisted bool) error {
	testComparisons := []complexityComparison{}
	if complexityLimitConfig.Depth != nil && complexityLimitConfig.Depth.ApplyLimit(isPersisted) {
		testComparisons = append(testComparisons,
			complexityComparison{complexityLimitConfig.Depth.Limit, cachedComplexity.Depth, fmt.Sprintf("The query depth %d exceeds the max query depth allowed (%d)", cachedComplexity.Depth, complexityLimitConfig.Depth.Limit)})
	}
	if complexityLimitConfig.TotalFields != nil && complexityLimitConfig.TotalFields.ApplyLimit(isPersisted) {
		testComparisons = append(testComparisons,
			complexityComparison{complexityLimitConfig.TotalFields.Limit, cachedComplexity.TotalFields, fmt.Sprintf("The total number of fields %d exceeds the limit allowed (%d)", cachedComplexity.TotalFields, complexityLimitConfig.TotalFields.Limit)})
	}
	if complexityLimitConfig.RootFields != nil && complexityLimitConfig.RootFields.ApplyLimit(isPersisted) {
		testComparisons = append(testComparisons,
			complexityComparison{complexityLimitConfig.RootFields.Limit, cachedComplexity.RootFields, fmt.Sprintf("The number of root fields %d exceeds the root field limit allowed (%d)", cachedComplexity.RootFields, complexityLimitConfig.RootFields.Limit)})
	}
	if complexityLimitConfig.RootFieldAliases != nil && complexityLimitConfig.RootFieldAliases.ApplyLimit(isPersisted) {
		testComparisons = append(testComparisons,
			complexityComparison{complexityLimitConfig.RootFieldAliases.Limit, cachedComplexity.RootFieldAliases, fmt.Sprintf("The number of root field aliases %d exceeds the root field aliases limit allowed (%d)", cachedComplexity.RootFieldAliases, complexityLimitConfig.RootFieldAliases.Limit)})
	}

	for _, comparison := range testComparisons {
		valid := comparison.field < 0 || comparison.cachedField <= comparison.field
		if !valid {
			return &httpGraphqlError{
				message:    comparison.errorMessage,
				statusCode: http.StatusBadRequest,
			}
		}
	}

	return nil
}

// ValidateStaticCost computes and validates that the estimated cost is within the configured limit.
func (o *OperationKit) ValidateStaticCost(opCtx *operationContext) error {
	costControl := o.operationProcessor.costControl
	if costControl == nil || !costControl.Enabled {
		return nil
	}

	// Compute and cache estimated cost once after planning
	if opCtx.preparedPlan != nil && opCtx.preparedPlan.preparedPlan != nil {
		if costCalc := opCtx.preparedPlan.preparedPlan.GetCostCalculator(); costCalc != nil {
			// Validate that variables/arguments are correct for the requirements in listSize
			var sliceReport operationreport.Report
			vs := opCtx.VariablesView()
			if opCtx.conditionsEvaluated {
				costCalc.ValidateSliceArgumentsWithConditions(vs, opCtx.conditionMask, &sliceReport)
			} else {
				costCalc.ValidateSliceArguments(vs, &sliceReport)
			}
			if sliceReport.HasErrors() {
				return &reportError{report: &sliceReport}
			}
			if opCtx.conditionsEvaluated {
				opCtx.costEstimated = costCalc.EstimateCostWithConditions(vs, opCtx.conditionMask)
			} else {
				opCtx.costEstimated = costCalc.EstimateCost(vs)
			}
			opCtx.costEstimatedSet = true
		}
	}

	if costControl.Mode != config.CostControlModeEnforce || costControl.MaxEstimatedLimit <= 0 {
		return nil
	}

	if !opCtx.costEstimatedSet {
		return &httpGraphqlError{
			message:    "cost control is enabled in enforce mode but the cost calculator is unavailable",
			statusCode: http.StatusInternalServerError,
		}
	}

	// A saturated estimate can exceed even the largest configurable limit.
	if opCtx.costEstimated == math.MaxInt {
		return &httpGraphqlError{
			message:    fmt.Sprintf("The estimated query cost is too large to enforce the configured limit %d", costControl.MaxEstimatedLimit),
			statusCode: http.StatusBadRequest,
		}
	}

	if opCtx.costEstimated > costControl.MaxEstimatedLimit {
		return &httpGraphqlError{
			message:    fmt.Sprintf("The estimated query cost %d exceeds the maximum allowed limit %d", opCtx.costEstimated, costControl.MaxEstimatedLimit),
			statusCode: http.StatusBadRequest,
		}
	}

	return nil
}

var (
	literalIF = []byte("if")
)

// conditionalsVariableNames returns a slice of variable names that are used as arguments
// in the skip/include conditionals. When conditional-planning mode is enabled, @skip,
// @include, and @defer remain symbolic and are NOT included in normalization cache keys.
func (o *OperationKit) conditionalsVariableNames() []string {
	if len(o.kit.doc.Directives) == 0 {
		return nil
	}
	conditionalMode := o.operationProcessor.parseKitOptions.enableConditionalPlanning
	variableNames := make(map[string]struct{}, len(o.kit.doc.Directives))
	for i := range o.kit.doc.Directives {
		name := o.kit.doc.DirectiveNameBytes(i)
		switch string(name) {
		case "skip", "include", "defer":
			if conditionalMode {
				continue
			}
			if value, ok := o.kit.doc.DirectiveArgumentValueByName(i, literalIF); ok {
				if value.Kind != ast.ValueKindVariable {
					continue
				}
				variableName := string(o.kit.doc.VariableValueNameBytes(value.Ref))
				variableNames[variableName] = struct{}{}
			}
		case "stream":
			if value, ok := o.kit.doc.DirectiveArgumentValueByName(i, literalIF); ok {
				if value.Kind != ast.ValueKindVariable {
					continue
				}
				// explicitly convert to string to not store unsafe reference in a map
				variableName := string(o.kit.doc.VariableValueNameBytes(value.Ref))
				variableNames[variableName] = struct{}{}
			}
		}
	}
	names := make([]string, len(variableNames))
	i := 0
	for name := range variableNames {
		names[i] = name
		i++
	}
	slices.Sort(names)
	return names
}

// appendLengthPrefixed appends "<len(s)>:<s>" to dst.
func appendLengthPrefixed(dst []byte, s string) []byte {
	dst = strconv.AppendInt(dst, int64(len(s)), 10)
	dst = append(dst, ':')
	return append(dst, s...)
}

func isCustomPersistedOperationIDChar(c byte) bool {
	// IDs become <id>.json filenames. Exclude separators without normalizing
	// otherwise valid printable ASCII, including spaces and periods.
	return c >= 0x20 && c <= 0x7e && c != '/' && c != '\\'
}

type parseKitOptions struct {
	apolloCompatibilityFlags                               config.ApolloCompatibilityFlags
	apolloRouterCompatibilityFlags                         config.ApolloRouterCompatibilityFlags
	disableExposingVariablesContentOnValidationError       bool
	allowInt64VariableValues                               bool
	relaxSubgraphOperationFieldSelectionMergingNullability bool
	allowStringLiteralsForEnums                            bool
	enableDefer                                            bool
	enableConditionalPlanning                              bool
	validateInlineArguments                                config.ValidateInlineArguments
	normalizationLimits                                    astnormalization.Limits
}

func createParseKit(options *parseKitOptions) *parseKit {
	normalizationOptions := buildNormalizationOptions(options.enableDefer, options.enableConditionalPlanning, options.validateInlineArguments, options.normalizationLimits)

	return &parseKit{
		parser:              astparser.NewParser(),
		doc:                 ast.NewSmallDocument(),
		keyGen:              xxhash.New(),
		sha256Hash:          sha256.New(),
		staticNormalizer:    astnormalization.NewWithOpts(normalizationOptions...),
		variablesNormalizer: astnormalization.NewVariablesNormalizer(),
		variablesRemapper:   astnormalization.NewVariablesMapper(),
		printer:             &astprinter.Printer{},
		normalizedOperation: &bytes.Buffer{},
		variablesValidator: variablesvalidation.NewVariablesValidator(variablesvalidation.VariablesValidatorOptions{
			ApolloCompatibilityFlags: apollocompatibility.Flags{
				ReplaceInvalidVarError: options.apolloCompatibilityFlags.ReplaceInvalidVarErrors.Enabled,
			},
			ApolloRouterCompatibilityFlags: apollocompatibility.ApolloRouterFlags{
				ReplaceInvalidVarError: options.apolloRouterCompatibilityFlags.ReplaceInvalidVarErrors.Enabled,
				SkipNullVariablesError: options.apolloRouterCompatibilityFlags.SkipNullVariablesError.Enabled,
			},
			DisableExposingVariablesContent: options.disableExposingVariablesContentOnValidationError,
			AllowInt64Values:                options.allowInt64VariableValues,
		}),
		inlineArgumentsIncludePersisted: options.validateInlineArguments.IncludePersistedOperations,
		operationValidator:              createOperationValidator(options),
	}
}

func buildNormalizationOptions(enableDefer bool, enableConditionalPlanning bool, validateInlineArguments config.ValidateInlineArguments, limits astnormalization.Limits) []astnormalization.Option {
	opts := []astnormalization.Option{
		astnormalization.WithLimits(limits),
		astnormalization.WithRemoveNotMatchingOperationDefinitions(),
		astnormalization.WithInlineFragmentSpreads(),
		astnormalization.WithRemoveFragmentDefinitions(),
		astnormalization.WithRemoveUnusedVariables(),
	}

	if enableConditionalPlanning {
		opts = append(opts,
			astnormalization.WithPreserveConditionals(),
			astnormalization.WithPrevalidationRules(
				astvalidation.SubscriptionSingleRootFieldSymbolic(),
				astvalidation.DeferStreamOnValidOperationsSymbolic(),
				astvalidation.DeferStreamHaveUniqueLabels(),
				astvalidation.DirectivesAreInValidLocations(),
				astvalidation.DirectivesAreUniquePerLocation(),
				astvalidation.StreamAppliedToListFieldsOnly(),
			),
		)
	} else if enableDefer {
		opts = append(opts,
			astnormalization.WithEnableDefer(),
			astnormalization.WithPrevalidationRules(
				astvalidation.DeferStreamOnValidOperations(),
				astvalidation.DeferStreamHaveUniqueLabels(),
				astvalidation.DirectivesAreInValidLocations(),
				astvalidation.StreamAppliedToListFieldsOnly(),
			),
		)
	}

	if validateInlineArguments.Enabled() {
		opts = append(opts, astnormalization.WithInlineArgumentsValidation(astnormalization.InlineArgumentsValidationOptions{
			Enforce:      validateInlineArguments.Enforcing(),
			ErrorMessage: validateInlineArguments.ErrorMessage,
			ErrorCode:    validateInlineArguments.ErrorCode,
			StatusCode:   validateInlineArguments.EnforceHTTPStatusCode,
		}))
	}

	return opts
}

func createOperationValidator(options *parseKitOptions) *astvalidation.OperationValidator {
	var opts []astvalidation.Option
	opts = append(opts, astvalidation.WithApolloCompatibilityFlags(
		apollocompatibility.Flags{
			UseGraphQLValidationFailedStatus: options.apolloCompatibilityFlags.UseGraphQLValidationFailedStatus.Enabled,
		},
	))
	if options.relaxSubgraphOperationFieldSelectionMergingNullability {
		opts = append(opts, astvalidation.WithRelaxFieldSelectionMergingNullability())
	}
	if options.allowStringLiteralsForEnums {
		opts = append(opts, astvalidation.WithAllowStringLiteralsForEnums())
	}
	return astvalidation.DefaultOperationValidator(opts...)
}

func NewOperationProcessor(opts OperationProcessorOptions) (*OperationProcessor, error) {
	if opts.Caches == nil {
		return nil, errors.New("operation processor: Caches is required")
	}
	if opts.ParseKitPoolSize <= 0 {
		opts.ParseKitPoolSize = 1
	}
	processor := &OperationProcessor{
		caches:                   opts.Caches,
		executor:                 opts.Executor,
		maxOperationSizeInBytes:  opts.MaxOperationSizeInBytes,
		persistedOperationClient: opts.PersistedOperationClient,
		parseKitSemaphore:        make(chan struct{}, opts.ParseKitPoolSize),
		introspectionEnabled:     opts.IntrospectionEnabled,
		parserTokenizerLimits:    opts.ParserTokenizerLimits,
		operationNameLengthLimit: opts.OperationNameLengthLimit,
		complexityLimits:         opts.ComplexityLimits,
		costControl:              opts.CostControl,
		parseKitOptions: &parseKitOptions{
			enableDefer:                                            opts.EnableDefer,
			enableConditionalPlanning:                              opts.EnableConditionalPlanning,
			apolloCompatibilityFlags:                               opts.ApolloCompatibilityFlags,
			apolloRouterCompatibilityFlags:                         opts.ApolloRouterCompatibilityFlags,
			disableExposingVariablesContentOnValidationError:       opts.DisableExposingVariablesContentOnValidationError,
			allowInt64VariableValues:                               opts.AllowInt64VariableValues,
			relaxSubgraphOperationFieldSelectionMergingNullability: opts.RelaxSubgraphOperationFieldSelectionMergingNullability,
			allowStringLiteralsForEnums:                            opts.AllowStringLiteralsForEnums,
			validateInlineArguments:                                opts.ValidateInlineArguments,
			normalizationLimits:                                    opts.NormalizationLimits,
		},
	}
	kitOptions := processor.parseKitOptions
	processor.parseKits.New = func() any { return createParseKit(kitOptions) }
	caches := opts.Caches
	if caches.Normalization != nil || caches.Validation != nil || caches.ComplexityCalculation != nil || caches.OperationHash != nil || opts.EnablePersistedOperationsCache ||
		caches.VariablesNormalization != nil || caches.RemapVariables != nil {
		processor.operationCache = &OperationCache{
			normalizationCache:          caches.Normalization,
			validationCache:             caches.Validation,
			complexityCache:             caches.ComplexityCalculation,
			operationHashCache:          caches.OperationHash,
			variablesNormalizationCache: caches.VariablesNormalization,
			remapVariablesCache:         caches.RemapVariables,
		}
	}
	if opts.EnablePersistedOperationsCache {
		processor.operationCache.automaticPersistedOperationCacheTtl = float64(opts.AutomaticPersistedOperationCacheTtl)
		processor.operationCache.persistedOperationVariableNames = map[string]persistedOperationVariableNames{}
		processor.operationCache.persistedOperationVariableNamesLock = &sync.RWMutex{}
		processor.operationCache.persistedOperationNormalizationCache = caches.PersistedOperation
	}

	return processor, nil
}

func (p *OperationProcessor) getKit() *parseKit {
	// Bound active parsers separately so idle kits can be collected after a burst.
	p.parseKitSemaphore <- struct{}{}
	return p.parseKits.Get().(*parseKit)
}

func (p *OperationProcessor) freeKit(kit *parseKit) {
	// Walkers can also hold references to the document. Discard the whole
	// kit if the input or the normalized operation grew too large.
	if cap(kit.doc.Input.RawBytes) <= 1<<20 && kit.normalizedOperation.Cap() <= 1<<20 {
		kit.numOperations = 0
		kit.keyGen.Reset()
		kit.doc.Reset()
		kit.doc.Input.Variables = nil
		kit.sha256Hash.Reset()
		kit.normalizedOperation.Reset()
		p.parseKits.Put(kit)
	}
	<-p.parseKitSemaphore
}

func (p *OperationProcessor) ReadBody(reader io.Reader, buf *bytes.Buffer) ([]byte, error) {
	if _, err := io.Copy(buf, reader); err != nil {
		// Set when http.MaxBytesReader is used before
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, &httpGraphqlError{
				message:    fmt.Sprintf("request body too large, max size is %d bytes", p.maxOperationSizeInBytes),
				statusCode: http.StatusRequestEntityTooLarge,
			}
		}
		if isNetTimeoutError(err) {
			return nil, newRequestBodyTimeoutError()
		}
		return nil, fmt.Errorf("failed to read request body: %w", err)
	}

	return buf.Bytes(), nil
}

// NewKit creates a new OperationKit. The kit is used to parse, normalize and
// validate operations. It also validates if the operation size is within the
// limit.
func (p *OperationProcessor) NewKit() (*OperationKit, error) {
	return NewOperationKit(p), nil
}
