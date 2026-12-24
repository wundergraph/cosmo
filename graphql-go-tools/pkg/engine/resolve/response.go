package resolve

import (
	"fmt"
	"io"
	"strings"
	"sync/atomic"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
)

type GraphQLSubscription struct {
	Trigger  GraphQLSubscriptionTrigger
	Response *GraphQLResponse
	Filter   *SubscriptionFilter
	// DeferRejectionConditions lists compiled (visibility && if) ConditionIDs
	// for any nested conditional @defer directives on this subscription. If any
	// evaluates true at runtime, the subscription is rejected before upstream
	// subscription startup.
	DeferRejectionConditions []ConditionID
}

type GraphQLSubscriptionTrigger struct {
	Input          []byte
	InputTemplate  InputTemplate
	QueryTemplate  *SubgraphQueryTemplate
	Variables      Variables
	Source         SubscriptionDataSource
	PostProcessing PostProcessingConfiguration
	QueryPlan      *QueryPlan
	SourceName     string
	SourceID       string
}

// GraphQLResponse contains an ordered tree of fetches and the response shape.
// Fields are filled in this order:
//
//  1. Planner fills RawFetches and Info fields.
//  2. PostProcessor processes RawFetches to build DataSources and Fetches.
//  3. Loader executes Fetches to collect all JSON data.
//  4. Resolver uses Data to create a final JSON shape that is returned as a response.
type GraphQLResponse struct {
	Data   *Object
	frozen *FrozenResponse

	RawFetches []*FetchItem
	Fetches    *FetchTreeNode

	// ConditionTable holds the immutable compiled @skip/@include/@defer boolean DAG for this plan.
	// Nil when the operation has no conditional directives (zero-cost constant-only fast path).
	ConditionTable *ConditionTable

	Info        *GraphQLResponseInfo
	DataSources []DataSourceInfo

	// The last expanded output is a capacity hint for repeated fields and aliases.
	expandedSize atomic.Uint32
	rows         rowLayouts
}

// FrozenResponse returns the pointer-free frozen representation of Data, if compiled.
func (g *GraphQLResponse) FrozenResponse() *FrozenResponse {
	if g == nil {
		return nil
	}
	return g.frozen
}

// SetFrozenResponse attaches a prebuilt FrozenResponse to g.
func (g *GraphQLResponse) SetFrozenResponse(f *FrozenResponse) {
	g.frozen = f
}

func (g *GraphQLResponse) SingleFlightAllowed() bool {
	if g == nil || g.Info == nil {
		return false
	}
	return g.Info.OperationType == ast.OperationTypeQuery && len(g.Info.AuthorizationCoordinates) == 0
}

type GraphQLDeferResponse struct {
	Response *GraphQLResponse
	Defers   []*DeferFetchGroup

	// DeferDescriptors lists every @defer fragment in the operation, keyed by ID.
	// Used to render `pending` entries in the initial response and to look up the
	// path / label of a defer at envelope-render time.
	DeferDescriptors map[int]DeferDescriptor

	// DeferTree is the execution tree built from DeferDescriptors during post-processing.
	// Nil until the buildDeferTree post-processor runs.
	DeferTree *DeferTreeNode
}

// DeferDescriptor describes a single @defer fragment for the incremental-delivery envelope.
type DeferDescriptor struct {
	ID       int      // Valid IDs start with 1.
	ParentID int      // ParentID is the id of the enclosing @defer (0 for top-level).
	Label    string   // Label is the user-supplied label (empty when none);
	Path     []string // Path is the response path of the fragment (where it was mounted in the operation);

	// DeferConditionID is the runtime condition from @defer(if: $var).
	// ConditionAlwaysTrue (0) means unconditionally deferred.
	DeferConditionID ConditionID
	// VisibilityConditionID is the runtime visibility condition from @skip/@include on or enclosing this fragment.
	// ConditionAlwaysTrue (0) means unconditionally visible.
	VisibilityConditionID ConditionID
	// DemandConditionID is the disjunction of visibility conditions of selections directly owned by this defer group.
	// ConditionAlwaysTrue (0) means at least one unconditional selection belongs to this defer.
	DemandConditionID ConditionID
}

// HasPotentiallyActiveDefers reports whether any defer descriptor is visible,
// actively deferred, and has active delivery demand under mask.
func (r *GraphQLDeferResponse) HasPotentiallyActiveDefers(mask ConditionMask) bool {
	if r == nil || len(r.DeferDescriptors) == 0 {
		return false
	}
	return HasPotentiallyActiveDefers(ComputeEffectiveDeferStates(r.DeferDescriptors, mask))
}

func (r *GraphQLDeferResponse) QueryPlanString() string {
	indent := func(s string) string {
		return strings.ReplaceAll(s, "\n", "\n    ")
	}

	primary := indent(r.Response.Fetches.QueryPlan().PrettyPrint())
	var secondary []string

	for _, g := range r.Defers {
		secondary = append(secondary, strings.ReplaceAll(g.Fetches.QueryPlan().PrettyPrint(), "\n", "\n    "))
	}

	return fmt.Sprintf(`
QueryPlan {
  Primary {
	%s
  }
  Deferred [
    %s
  ]
}
`, primary, strings.Join(secondary, "\n"))
}

type DeferFetchGroup struct {
	DeferID int
	Fetches *FetchTreeNode
}

type GraphQLResponseInfo struct {
	OperationType ast.OperationType
	// AuthorizationCoordinates lists every protected field selected by the operation,
	// deduplicated by {DataSourceID, TypeName, FieldName}. It is populated once per plan by the
	// postprocess package while building the fetch tree, and drives pre-fetch field authorization.
	AuthorizationCoordinates []AuthorizationCoordinate
}

// AuthorizationCoordinate is a protected field coordinate paired with the data source that resolves it.
type AuthorizationCoordinate struct {
	DataSourceID string
	Coordinate   GraphCoordinate
	// ConditionID gates pre-fetch authorization when the protected field is conditional.
	// ConditionAlwaysTrue (0) means always required.
	ConditionID ConditionID
}

type RenameTypeName struct {
	From, To []byte
}

type ResponseWriter interface {
	io.Writer
}

type DeferResponseWriter interface {
	ResponseWriter
	// Flush sends the buffered payload. final is true when no further payloads
	// will follow, including an initial result with no surviving deferred work.
	// Transports can use it to close the stream with the final payload.
	Flush(final bool) error
	// Complete releases transport resources after a committed response, including
	// when execution fails before producing a final payload.
	Complete()
}

type SubscriptionResponseWriter interface {
	ResponseWriter
	Flush() error
	Complete()
	Heartbeat() error
	Error(data []byte)
}

func writeGraphqlResponse(buf *BufPair, writer io.Writer, ignoreData bool) (err error) {
	hasErrors := buf.Errors.Len() != 0
	hasData := buf.Data.Len() != 0 && !ignoreData

	err = writeSafe(err, writer, lBrace)

	if hasErrors {
		err = writeSafe(err, writer, quote)
		err = writeSafe(err, writer, literalErrors)
		err = writeSafe(err, writer, quote)
		err = writeSafe(err, writer, colon)
		err = writeSafe(err, writer, lBrack)
		err = writeSafe(err, writer, buf.Errors.Bytes())
		err = writeSafe(err, writer, rBrack)
		err = writeSafe(err, writer, comma)
	}

	err = writeSafe(err, writer, quote)
	err = writeSafe(err, writer, literalData)
	err = writeSafe(err, writer, quote)
	err = writeSafe(err, writer, colon)

	if hasData {
		_, err = writer.Write(buf.Data.Bytes())
	} else {
		err = writeSafe(err, writer, literal.NULL)
	}
	err = writeSafe(err, writer, rBrace)

	return err
}

func writeSafe(err error, writer io.Writer, data []byte) error {
	if err != nil {
		return err
	}
	_, err = writer.Write(data)
	return err
}

func writeFlushComplete(writer SubscriptionResponseWriter, msg []byte) error {
	_, err := writer.Write(msg)
	if err != nil {
		return err
	}
	err = writer.Flush()
	if err != nil {
		return err
	}
	writer.Complete()
	return nil
}
