package grpcdatasource

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

type countingStubTransport struct {
	calls atomic.Int64
}

func (s *countingStubTransport) Invoke(_ context.Context, _ string, _ any, _ any) error {
	s.calls.Add(1)
	return nil
}

func (s *countingStubTransport) InvokeMessage(_ context.Context, _ string, _ protoreflect.ProtoMessage, _ protoreflect.ProtoMessage) error {
	s.calls.Add(1)
	return nil
}

func TestCollectRootSelectionFieldRefsHandlesNestedFragments(t *testing.T) {
	doc, report := astparser.ParseGraphqlDocumentString(`
		query NestedRoot {
			directField
			... {
				bareFragField
				... on Query {
					typedFragField
					__typename
				}
			}
		}
	`)
	require.False(t, report.HasErrors())

	ssRef := doc.OperationDefinitions[0].SelectionSet
	refs := collectRootSelectionFieldRefs(&doc, ssRef)

	var names []string
	for _, ref := range refs {
		names = append(names, doc.FieldNameString(ref))
	}
	assert.Equal(t, []string{"directField", "bareFragField", "typedFragField", "__typename"}, names)
}

func TestGRPCDataSourceConditionalExecutionAndFailClosed(t *testing.T) {
	cb := resolve.NewConditionBuilder(resolve.DefaultMaxConditionNodes)
	condA := cb.Var("callA", false)
	condB := cb.Var("callB", false)
	table, err := cb.Build()
	require.NoError(t, err)

	stub := &countingStubTransport{}
	ds := &DataSource{
		transport:          stub,
		isConditional:      true,
		relevantConditions: []resolve.ConditionID{condA, condB},
		pool:               arena.NewArenaPool(),
		program: &program{
			stages: []stage{
				{
					fetches: []fetchProgram{
						{methodName: "MethodA", conditionID: condA},
						{methodName: "MethodB", conditionID: condB},
					},
				},
			},
		},
	}

	assert.True(t, ds.IsConditional())
	assert.Equal(t, []resolve.ConditionID{condA, condB}, ds.RelevantConditionIDs())

	t.Run("fails closed when ConditionsFromContext is missing on conditional gRPC plan", func(t *testing.T) {
		_, err := ds.Load(context.Background(), nil, []byte(`{}`))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "evaluated conditions")
		assert.Equal(t, int64(0), stub.calls.Load())
	})

	t.Run("fails closed when hasDynamicCond is true even if isConditional flag was omitted", func(t *testing.T) {
		dynamicOnlyDS := &DataSource{
			transport:      stub,
			isConditional:  false,
			hasDynamicCond: true,
			pool:           arena.NewArenaPool(),
			program: &program{
				stages: []stage{{fetches: []fetchProgram{{methodName: "MethodA", conditionID: condA}}}},
			},
		}
		_, err := dynamicOnlyDS.Load(context.Background(), nil, []byte(`{}`))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "evaluated conditions")
		assert.Equal(t, int64(0), stub.calls.Load())
	})

	t.Run("skips all inactive RPC calls cleanly without invoking transport", func(t *testing.T) {
		v, err := astjson.ParseBytes([]byte(`{"callA":false,"callB":false}`))
		require.NoError(t, err)
		mask, err := resolve.EvaluateConditions(table, resolve.NewVariablesView(v, nil))
		require.NoError(t, err)

		ctx := resolve.WithConditionsContext(context.Background(), mask)
		out, err := ds.Load(ctx, nil, []byte(`{}`))
		require.NoError(t, err)
		assert.Equal(t, `{"data":{}}`, string(out))
		assert.Equal(t, int64(0), stub.calls.Load(), "skipped RPCs must invoke zero transport calls")
	})

	t.Run("incomplete condition mask fails closed across two stages before executing stage 0", func(t *testing.T) {
		incompleteDS := &DataSource{
			transport:          stub,
			isConditional:      true,
			relevantConditions: []resolve.ConditionID{condA, resolve.ConditionID(70)},
			pool:               arena.NewArenaPool(),
			program: &program{
				stages: []stage{
					{
						fetches: []fetchProgram{
							{methodName: "UnconditionalStage0", conditionID: resolve.ConditionAlwaysTrue},
						},
					},
					{
						fetches: []fetchProgram{
							{methodName: "OutOfRangeStage1", conditionID: resolve.ConditionID(70)},
						},
					},
				},
			},
		}
		v, err := astjson.ParseBytes([]byte(`{"callA":true,"callB":false}`))
		require.NoError(t, err)
		mask, err := resolve.EvaluateConditions(table, resolve.NewVariablesView(v, nil))
		require.NoError(t, err)

		_, err = incompleteDS.Load(resolve.WithConditionsContext(context.Background(), mask), nil, []byte(`{}`))
		require.Error(t, err)
		assert.Equal(t, int64(0), stub.calls.Load(), "incomplete mask must abort BEFORE starting stage 0")
	})
}

func TestGRPCRequestIdentityDistinguishesDifferentRPCConditionAssignments(t *testing.T) {
	// Two gRPC datasources with identical condition IDs (2) and identical evaluated
	// bitmask ($x = false), but different RPC-to-condition assignments:
	// Plan A: avatar guarded by cond 2, balance unconditional
	// Plan B: avatar unconditional, balance guarded by cond 2
	cb := resolve.NewConditionBuilder(resolve.DefaultMaxConditionNodes)
	condX := cb.Var("x", false)
	table, err := cb.Build()
	require.NoError(t, err)

	v, err := astjson.ParseBytes([]byte(`{"x":false}`))
	require.NoError(t, err)
	mask, err := resolve.EvaluateConditions(table, resolve.NewVariablesView(v, nil))
	require.NoError(t, err)

	dsA := &DataSource{
		isConditional:      true,
		hasAnyCondition:    true,
		programFingerprint: 1001,
		callConditions:     []resolve.ConditionID{condX, resolve.ConditionAlwaysTrue},
	}
	dsB := &DataSource{
		isConditional:      true,
		hasAnyCondition:    true,
		programFingerprint: 1001, // identical fingerprint isolates the active-call bitmask!
		callConditions:     []resolve.ConditionID{resolve.ConditionAlwaysTrue, condX},
	}

	idA, err := dsA.RequestIdentity(mask)
	require.NoError(t, err)
	idB, err := dsB.RequestIdentity(mask)
	require.NoError(t, err)
	assert.NotEqual(t, idA, idB, "identical stripped operations with different active RPC sets must never collide")

	// Also verify same datasource produces distinct identities for $x=false vs $x=true.
	vTrue, err := astjson.ParseBytes([]byte(`{"x":true}`))
	require.NoError(t, err)
	maskTrue, err := resolve.EvaluateConditions(table, resolve.NewVariablesView(vTrue, nil))
	require.NoError(t, err)
	idATrue, err := dsA.RequestIdentity(maskTrue)
	require.NoError(t, err)
	assert.NotEqual(t, idA, idATrue)
}
