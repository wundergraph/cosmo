package core

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/internal/expr"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

func operationScope(blocker *OperationBlocker) *handlerScope {
	ctx := &requestContext{logger: zap.NewNop(), operation: &operationContext{clientInfo: &ClientInfo{}}, telemetry: &requestTelemetryAttributes{}}
	r := httptest.NewRequest(http.MethodPost, "/graphql", nil)
	return &handlerScope{
		h:              &PreHandler{operationBlocker: blocker, spanNameFormatter: func(*http.Request) string { return "graphql" }},
		requestContext: ctx, r: r, routerSpan: trace.SpanFromContext(r.Context()),
	}
}

func TestOperationBlockerDispatch(t *testing.T) {
	for _, tc := range []struct {
		name      string
		opts      OperationBlockerOptions
		kind      string
		persisted bool
		want      error
	}{
		{"disabled", OperationBlockerOptions{}, OperationTypeMutation, false, nil},
		{"safelist only", OperationBlockerOptions{SafelistEnabled: true}, OperationTypeQuery, false, nil},
		{"mutation", OperationBlockerOptions{BlockMutations: BlockMutationOptions{Enabled: true}}, OperationTypeMutation, false, ErrMutationOperationBlocked},
		{"subscription", OperationBlockerOptions{BlockSubscriptions: BlockSubscriptionOptions{Enabled: true}}, OperationTypeSubscription, false, ErrSubscriptionOperationBlocked},
		{"non persisted", OperationBlockerOptions{BlockNonPersisted: BlockNonPersistedOptions{Enabled: true}}, OperationTypeQuery, false, ErrNonPersistedOperationBlocked},
		{"persisted", OperationBlockerOptions{BlockPersisted: BlockPersistedOptions{Enabled: true}}, OperationTypeQuery, true, ErrPersistedOperationBlocked},
		{"matching expression", OperationBlockerOptions{BlockMutations: BlockMutationOptions{Enabled: true, Condition: "request.operation.name == 'Save' && request.operation.type == 'mutation'"}}, OperationTypeMutation, false, ErrMutationOperationBlocked},
		{"subscription expression", OperationBlockerOptions{BlockSubscriptions: BlockSubscriptionOptions{Enabled: true, Condition: "request.operation.type == 'subscription'"}}, OperationTypeSubscription, false, ErrSubscriptionOperationBlocked},
		{"persisted expression", OperationBlockerOptions{BlockPersisted: BlockPersistedOptions{Enabled: true, Condition: "request.operation.name == 'Save'"}}, OperationTypeQuery, true, ErrPersistedOperationBlocked},
		{"non-persisted expression", OperationBlockerOptions{BlockNonPersisted: BlockNonPersistedOptions{Enabled: true, Condition: "request.operation.name == 'Save'"}}, OperationTypeQuery, false, ErrNonPersistedOperationBlocked},
		{"other operation", OperationBlockerOptions{BlockMutations: BlockMutationOptions{Enabled: true, Condition: "request.operation.name == 'Update'"}}, OperationTypeMutation, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.opts.exprManager = expr.CreateNewExprManager()
			blocker, err := NewOperationBlocker(&tc.opts)
			require.NoError(t, err)
			s := operationScope(blocker)
			kit := &OperationKit{parsedOperation: &ParsedOperation{Type: tc.kind, IsPersistedOperation: tc.persisted, Request: GraphQLRequest{OperationName: "Save"}}}
			err = s.identifyOperation(kit)
			if tc.want == nil {
				require.NoError(t, err)
			} else {
				require.Equal(t, &httpGraphqlError{message: tc.want.Error(), statusCode: http.StatusOK, kind: errorKindBlocked}, err)
			}
			require.Equal(t, tc.kind, s.requestContext.operation.opType)
			require.Equal(t, "Save", s.requestContext.operation.name)
		})
	}
}

func BenchmarkIdentifyOperationWithoutBlockingOrTelemetry(b *testing.B) {
	blocker, err := NewOperationBlocker(&OperationBlockerOptions{})
	require.NoError(b, err)
	empty, err := newAttributeExpressions(nil, expr.CreateNewExprManager())
	require.NoError(b, err)
	newScope := func() *handlerScope {
		s := operationScope(blocker)
		// The graph mux always compiles a metric expression set, even when empty.
		s.requestContext.telemetry.metricAttributeExpressions = empty
		return s
	}
	kit := &OperationKit{parsedOperation: &ParsedOperation{Type: OperationTypeQuery, Request: GraphQLRequest{OperationName: "Products"}}}
	b.Run("serial", func(b *testing.B) {
		s := newScope()
		require.NoError(b, s.identifyOperation(kit))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := s.identifyOperation(kit); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("parallel", func(b *testing.B) {
		require.NoError(b, newScope().identifyOperation(kit))
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			s := newScope()
			for pb.Next() {
				if err := s.identifyOperation(kit); err != nil {
					b.Error(err)
				}
			}
		})
	})
}
