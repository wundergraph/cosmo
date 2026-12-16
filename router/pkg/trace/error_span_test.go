package trace

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type countedError struct{ calls int }

func (e *countedError) Error() string {
	e.calls++
	return "failed"
}

func TestNonRecordingSpansSkipErrorFormatting(t *testing.T) {
	err := &countedError{}
	AttachErrToSpanFromContext(t.Context(), err)
	AttachErrToSpan(trace.SpanFromContext(t.Context()), err)
	require.Zero(t, err.calls)
	AttachErrToSpan(nil, err)
	require.Zero(t, err.calls)

	provider := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))
	defer func() { require.NoError(t, provider.Shutdown(t.Context())) }()
	ctx, span := provider.Tracer("router").Start(t.Context(), "dropped")
	defer span.End()
	require.True(t, span.SpanContext().IsValid())
	require.False(t, span.IsRecording())
	AttachErrToSpanFromContext(ctx, err)
	require.Zero(t, err.calls)

	remote := trace.ContextWithRemoteSpanContext(t.Context(), span.SpanContext().WithTraceFlags(trace.FlagsSampled))
	sampled := trace.SpanFromContext(remote)
	require.True(t, sampled.SpanContext().IsSampled())
	require.False(t, sampled.IsRecording())
	AttachErrToSpanFromContext(remote, err)
	require.Zero(t, err.calls)
}

type recordOnlySampler struct{}

func (recordOnlySampler) ShouldSample(sdktrace.SamplingParameters) sdktrace.SamplingResult {
	return sdktrace.SamplingResult{Decision: sdktrace.RecordOnly}
}

func (recordOnlySampler) Description() string { return "record only" }

func TestRecordingSpanRetainsErrorStatusAndEvents(t *testing.T) {
	for _, tc := range []struct {
		sampler sdktrace.Sampler
		sampled bool
	}{
		{sdktrace.AlwaysSample(), true},
		{recordOnlySampler{}, false},
	} {
		t.Run(tc.sampler.Description(), func(t *testing.T) {
			rec := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec), sdktrace.WithSampler(tc.sampler))
			defer func() { require.NoError(t, provider.Shutdown(t.Context())) }()
			ctx, span := provider.Tracer("router").Start(t.Context(), "request")
			require.True(t, span.IsRecording())
			require.Equal(t, tc.sampled, span.SpanContext().IsSampled())
			AttachErrToSpan(span, nil)
			AttachErrToSpanFromContext(ctx, nil)
			AttachErrToSpan(span, errors.New("first"))
			AttachErrToSpanFromContext(ctx, errors.New("second\xff"))
			span.End()
			require.Len(t, rec.Ended(), 1)
			got := rec.Ended()[0]
			require.Equal(t, sdktrace.Status{Code: codes.Error, Description: "second�"}, got.Status())
			require.Equal(t, []attribute.KeyValue{attribute.Bool("wg.request.error", true)}, got.Attributes())
			events := got.Events()
			require.Len(t, events, 2)
			for i, message := range []string{"first", "second\xff"} {
				require.Equal(t, "exception", events[i].Name)
				require.Equal(t, []attribute.KeyValue{
					attribute.String("exception.type", "*errors.errorString"),
					attribute.String("exception.message", message),
				}, events[i].Attributes)
			}
		})
	}
}

func BenchmarkNonRecordingSpanError(b *testing.B) {
	err := errors.Join(errors.New("failed to fetch"), errors.New("service unavailable"))
	ctx := b.Context()
	b.Run("serial", func(b *testing.B) {
		AttachErrToSpanFromContext(ctx, err)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			AttachErrToSpanFromContext(ctx, err)
		}
	})
	b.Run("parallel", func(b *testing.B) {
		AttachErrToSpanFromContext(ctx, err)
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				AttachErrToSpanFromContext(ctx, err)
			}
		})
	})
}
