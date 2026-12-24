package core

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func subgraphFailure(tb testing.TB, service string, codes ...string) error {
	tb.Helper()
	failure := resolve.NewSubgraphError(resolve.DataSourceInfo{Name: service}, "query", "", 503)
	failure.AppendDownstreamError(&resolve.GraphQLError{Message: "without extensions"})
	for _, code := range codes {
		ext, err := astjson.ParseBytes(fmt.Appendf(nil, `{"code":%q}`, code))
		require.NoError(tb, err)
		failure.AppendDownstreamError(&resolve.GraphQLError{Message: "failed", Extensions: ext})
	}
	return failure
}

func TestFinalResponseErrorMetadata(t *testing.T) {
	a := subgraphFailure(t, "reviews", "A", "B", "A")
	b := subgraphFailure(t, "products", "C")
	c := subgraphFailure(t, "reviews", "A")
	plain := errors.New("other")
	for _, tc := range []struct {
		name            string
		err             error
		services, codes []string
	}{
		{"standalone", a, nil, nil},
		{"wrapped standalone", fmt.Errorf("fetch: %w", b), nil, nil},
		{"wrapped join", fmt.Errorf("fetch: %w", errors.Join(a, b)), nil, nil},
		{"non subgraph errors", errors.Join(plain, plain), []string{}, []string{}},
		{"no extensions", errors.Join(subgraphFailure(t, "reviews")), []string{"reviews"}, []string{}},
		{"repeated service and codes", errors.Join(a, b, c), []string{"reviews", "products"}, []string{"A", "B", "C", "A"}},
		{"first matching fetch in each group", errors.Join(errors.Join(plain, a, c), fmt.Errorf("outer: %w", errors.Join(b, c))), []string{"reviews", "products"}, []string{"A", "B", "C"}},
		{"mixed", errors.Join(plain, b, plain, a), []string{"products", "reviews"}, []string{"C", "A", "B"}},
		{"canceled", errors.Join(context.Canceled, b), nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc := &requestContext{}
			trackFinalResponseError(withRequestContext(t.Context(), rc), tc.err)
			require.Same(t, tc.err, rc.error)
			require.Same(t, tc.err, rc.expressionContext.Request.Error)
			require.Equal(t, tc.services, rc.graphQLErrorServices)
			require.Equal(t, tc.codes, rc.graphQLErrorCodes)
		})
	}
}

func BenchmarkFinalResponseError(b *testing.B) {
	err := errors.Join(
		subgraphFailure(b, "reviews", "A", "B"),
		errors.Join(subgraphFailure(b, "products", "C"), subgraphFailure(b, "products", "C")),
		fmt.Errorf("fetch: %w", subgraphFailure(b, "reviews")),
	)
	b.Run("serial", func(b *testing.B) {
		ctx := withRequestContext(b.Context(), &requestContext{})
		trackFinalResponseError(ctx, err)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			trackFinalResponseError(ctx, err)
		}
	})
	b.Run("parallel", func(b *testing.B) {
		trackFinalResponseError(withRequestContext(b.Context(), &requestContext{}), err)
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			ctx := withRequestContext(b.Context(), &requestContext{})
			for pb.Next() {
				trackFinalResponseError(ctx, err)
			}
		})
	})
}
