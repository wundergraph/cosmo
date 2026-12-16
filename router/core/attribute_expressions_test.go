package core

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/internal/expr"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"go.opentelemetry.io/otel/attribute"
)

func TestVisitorCheckForRequestAuthAccess_Visit(t *testing.T) {
	for _, tt := range []struct {
		name            string
		expr            string
		expectedHasAuth bool
	}{
		{
			name:            "using request",
			expr:            "request != nil ? 'yes' : 'no'",
			expectedHasAuth: false,
		},
		{
			name:            "using request.auth",
			expr:            "request.auth != nil ? 'yes' : 'no'",
			expectedHasAuth: true,
		},
		{
			name:            "using request.auth.isAuthenticated",
			expr:            "request.auth.isAuthenticated ? 'yes' : 'no'",
			expectedHasAuth: true,
		},
		{
			name:            "using request.header",
			expr:            "request.header.Get('X-Header')",
			expectedHasAuth: false,
		},
		{
			name:            "using request.header and request.auth",
			expr:            "request.auth.isAuthenticated ? request.header.Get('X-Header') : ''",
			expectedHasAuth: true,
		},
		{
			name:            "using request.auth.scopes",
			expr:            "'test' in request.auth.scopes ? 'yes' : 'no'",
			expectedHasAuth: true,
		},
		{
			name:            "using request.auth.claims",
			expr:            "request.auth.claims['val'] == 'test' ? 'yes' : 'no'",
			expectedHasAuth: true,
		},
		{
			name:            "using request.url and request.auth.claims",
			expr:            "request.auth.claims['val'] == 'test' || request.url.path == '/test' ? 'yes' : 'no'",
			expectedHasAuth: true,
		},
		{
			name:            "using request.auth as an argument in a array function",
			expr:            "one(request.auth.scopes, # == 'test') ? 'yes' : 'no'",
			expectedHasAuth: true,
		},
		{
			name:            "using request.auth as an argument in a map function",
			expr:            "values(request.auth.claims) == ['test'] ? 'yes' : 'no'",
			expectedHasAuth: true,
		},
		{
			name:            "using request.auth as an argument of len and request url path",
			expr:            "request.url.path + string(len(request.auth.claims))",
			expectedHasAuth: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := expr.RequestOperationBucketVisitor{}
			manager := expr.CreateNewExprManager()
			out, err := manager.CompileExpression(tt.expr, reflect.String, &v)
			assert.NoError(t, err)
			assert.NotNil(t, out)
			assert.Equal(t, tt.expectedHasAuth, v.Bucket == expr.BucketAuth)
		})
	}

}

func TestNewAttributeExpressions_SplitsExpressionsUsingAuth(t *testing.T) {
	attrs := []config.CustomAttribute{
		{
			Key: "attr1",
			ValueFrom: &config.CustomDynamicAttribute{
				Expression: "request.url.path",
			},
		},
		{
			Key: "attr2",
			ValueFrom: &config.CustomDynamicAttribute{
				Expression: "request.auth.isAuthenticated == true ? 'yes' : 'no'",
			},
		},
	}

	manager := expr.CreateNewExprManager()
	attrExpr, err := newAttributeExpressions(attrs, manager)
	assert.NoError(t, err)
	require.NotNil(t, attrExpr)

	assert.Condition(t, func() bool {
		for _, it := range attrExpr.expressions[expr.BucketDefault] {
			if it.Key == "attr1" {
				return true
			}
		}
		return false
	}, "expected Key == attr1 in items")

	assert.Condition(t, func() bool {
		for _, it := range attrExpr.expressions[expr.BucketAuth] {
			if it.Key == "attr2" {
				return true
			}
		}
		return false
	}, "expected Key == attr2 in items")

	reqCtx := requestContext{
		expressionContext: expr.Context{
			Request: expr.Request{
				URL: expr.RequestURL{
					Path: "/some/path",
				},
				Auth: expr.RequestAuth{
					IsAuthenticated: true,
				},
			},
		},
	}

	val, err := attrExpr.expressionsAttributes(&reqCtx.expressionContext, expr.BucketDefault)
	assert.NoError(t, err)
	require.Len(t, val, 1)
	assert.Equal(t, "/some/path", val[0].Value.AsString())

	val2, err2 := attrExpr.expressionsAttributes(&reqCtx.expressionContext, expr.BucketAuth)
	assert.NoError(t, err2)
	require.Len(t, val2, 1)
	assert.Equal(t, "yes", val2[0].Value.AsString())
}

func TestOperationCacheAttributesUseCompletedStages(t *testing.T) {
	var attrs []config.CustomAttribute
	for _, name := range []string{
		"persistedOperationCacheHit", "normalizationCacheHit", "variablesNormalizationCacheHit",
		"variablesRemappingCacheHit", "planCacheHit",
	} {
		attrs = append(attrs, config.CustomAttribute{Key: name, ValueFrom: &config.CustomDynamicAttribute{
			Expression: "request.operation." + name + " ? 'hit' : 'miss'",
		}})
	}
	attrs = append(attrs, config.CustomAttribute{Key: "planned", ValueFrom: &config.CustomDynamicAttribute{
		Expression: "request.operation.planCacheHit ? request.operation.name : request.operation.variables",
	}})
	programs, err := newAttributeExpressions(attrs, expr.CreateNewExprManager())
	require.NoError(t, err)
	var ctx expr.Context
	check := func(stage expr.AttributeBucket, want ...attribute.KeyValue) {
		t.Helper()
		got, err := programs.expressionsAttributes(&ctx, stage)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	check(expr.BucketDefault)
	op := &ctx.Request.Operation
	op.Name = "Product"
	op.Variables = `{"id":2}`
	op.PersistedOperationCacheHit = true
	check(expr.BucketPersistedOperation, attribute.String("persistedOperationCacheHit", "hit"))
	op.NormalizationCacheHit = true
	op.VariablesRemappingCacheHit = true
	check(expr.BucketNormalizationTime,
		attribute.String("normalizationCacheHit", "hit"),
		attribute.String("variablesNormalizationCacheHit", "miss"),
		attribute.String("variablesRemappingCacheHit", "hit"))
	check(expr.BucketPlanningTime, attribute.String("planCacheHit", "miss"), attribute.String("planned", op.Variables))
	op.PlanCacheHit = true
	check(expr.BucketPlanningTime, attribute.String("planCacheHit", "hit"), attribute.String("planned", op.Name))
}

func BenchmarkPlanCacheAttribute(b *testing.B) {
	programs, err := newAttributeExpressions([]config.CustomAttribute{
		{Key: "plan", ValueFrom: &config.CustomDynamicAttribute{Expression: "request.operation.planCacheHit ? 'hit' : 'miss'"}},
	}, expr.CreateNewExprManager())
	require.NoError(b, err)
	var ctx expr.Context
	evaluate := func() {
		ctx.Request.Operation.PlanCacheHit = false
		for stage := expr.BucketDefault; stage <= expr.BucketPlanningTime; stage++ {
			if stage == expr.BucketPlanningTime {
				ctx.Request.Operation.PlanCacheHit = true
			}
			if _, err := programs.expressionsAttributes(&ctx, stage); err != nil {
				b.Fatal(err)
			}
		}
	}
	evaluate()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		evaluate()
	}
}
