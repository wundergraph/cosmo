package core

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/internal/expr"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/zap"
)

type telemetryLookupContext struct {
	context.Context
	lookups int
}

func (ctx *telemetryLookupContext) Value(key any) any {
	ctx.lookups++
	return ctx.Context.Value(key)
}

func TestEmptyExpressionSetsSkipSpanLookup(t *testing.T) {
	empty, err := newAttributeExpressions(nil, expr.CreateNewExprManager())
	require.NoError(t, err)
	for _, set := range []*attributeExpressions{nil, empty} {
		ctx := &telemetryLookupContext{Context: t.Context()}
		rc := &requestContext{telemetry: &requestTelemetryAttributes{
			telemetryAttributeExpressions: set, metricAttributeExpressions: set, tracingAttributeExpressions: set,
		}}
		setTelemetryAttributes(ctx, rc, expr.BucketDefault)
		require.Zero(t, ctx.lookups)
		require.Nil(t, rc.telemetry.metricAttrs)
		require.Nil(t, rc.telemetry.traceAttrs)
	}
}

func TestConfiguredExpressionDestinations(t *testing.T) {
	expressions, err := newAttributeExpressions([]config.CustomAttribute{{
		Key: "path", ValueFrom: &config.CustomDynamicAttribute{Expression: "request.url.path"},
	}}, expr.CreateNewExprManager())
	require.NoError(t, err)
	values := []attribute.KeyValue{attribute.String("path", "/graphql")}
	for _, tc := range []struct {
		name                  string
		common, metric, trace *attributeExpressions
		metrics, traces       []attribute.KeyValue
	}{
		{"common", expressions, nil, nil, values, values},
		{"metrics", nil, expressions, nil, values, nil},
		{"tracing", nil, nil, expressions, nil, values},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc := &requestContext{logger: zap.NewNop(), telemetry: &requestTelemetryAttributes{
				mapper: &attributeMapper{}, metricsEnabled: true, traceEnabled: true,
				telemetryAttributeExpressions: tc.common, metricAttributeExpressions: tc.metric, tracingAttributeExpressions: tc.trace,
			}}
			rc.expressionContext.Request.URL.Path = "/graphql"
			rec := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
			defer func() { require.NoError(t, provider.Shutdown(t.Context())) }()
			ctx, span := provider.Tracer("router").Start(t.Context(), "request")
			require.True(t, span.IsRecording())
			setTelemetryAttributes(ctx, rc, expr.BucketDefault)
			span.End()
			require.Len(t, rec.Ended(), 1)
			require.Equal(t, tc.traces, rec.Ended()[0].Attributes())
			require.Equal(t, tc.metrics, rc.telemetry.metricAttrs)
			require.Equal(t, tc.traces, rc.telemetry.traceAttrs)
		})
	}
}
