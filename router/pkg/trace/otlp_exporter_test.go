package trace

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// wireClient keeps what the clients of OpenTelemetry would send.
type wireClient struct {
	sent []byte
	err  error
}

func (c *wireClient) Start(context.Context) error { return nil }
func (c *wireClient) Stop(context.Context) error  { return nil }
func (c *wireClient) UploadTraces(_ context.Context, spans []*tracepb.ResourceSpans) error {
	b, err := proto.Marshal(&coltracepb.ExportTraceServiceRequest{ResourceSpans: spans})
	c.sent = b
	return errors.Join(err, c.err)
}

func exporterSpans() tracetest.SpanStubs {
	state, _ := oteltrace.ParseTraceState("vendor=value")
	spanContext := func(id byte, remote bool) oteltrace.SpanContext {
		return oteltrace.NewSpanContext(oteltrace.SpanContextConfig{
			TraceID: oteltrace.TraceID{1, 2, id}, SpanID: oteltrace.SpanID{3, id}, TraceFlags: oteltrace.FlagsSampled, TraceState: state, Remote: remote,
		})
	}
	res := resource.NewWithAttributes("https://example.com/resource", attribute.String("service.name", "router"), attribute.Int("process.pid", 7))
	start := time.Unix(1700000000, 123456789)
	long := string(make([]byte, 40_000))
	stubs := tracetest.SpanStubs{
		{
			Name: "query Example", SpanContext: spanContext(1, false), Parent: spanContext(2, true), SpanKind: oteltrace.SpanKindServer,
			StartTime: start, EndTime: start.Add(time.Second),
			Attributes: []attribute.KeyValue{
				attribute.String("string", "ü"), attribute.String("empty", ""), attribute.String("long", long), attribute.Bool("true", true), attribute.Bool("false", false),
				attribute.Int("int", 200), attribute.Int("negative", -1), attribute.Int("zero", 0), attribute.Float64("float", 1.5), attribute.Float64("nothing", 0),
				attribute.StringSlice("strings", []string{"a", "", "b"}), attribute.StringSlice("none", nil),
			},
			Events: []sdktrace.Event{
				{Name: "exception", Time: start, Attributes: []attribute.KeyValue{attribute.String("exception.message", "failed")}, DroppedAttributeCount: 2},
				{Name: "empty"},
			},
			Links:             []sdktrace.Link{{SpanContext: spanContext(3, true), Attributes: []attribute.KeyValue{attribute.Bool("link", true)}, DroppedAttributeCount: 1}},
			Status:            sdktrace.Status{Code: codes.Error, Description: "failed"},
			DroppedAttributes: 3, DroppedEvents: 4, DroppedLinks: 5, Resource: res,
			InstrumentationScope: instrumentation.Scope{Name: "one", Version: "1.0", SchemaURL: "https://example.com/scope", Attributes: attribute.NewSet(attribute.String("scope", "attribute"))},
		},
		{Name: "unspecified", Resource: res},
	}
	for kind := oteltrace.SpanKindInternal; kind <= oteltrace.SpanKindConsumer; kind++ {
		stubs = append(stubs, tracetest.SpanStub{
			Name: kind.String(), SpanContext: spanContext(byte(kind)+10, false), SpanKind: kind, StartTime: start, EndTime: start,
			Status: sdktrace.Status{Code: codes.Ok}, Resource: res, InstrumentationScope: instrumentation.Scope{Name: "two"},
		})
	}
	return stubs
}

func exportedBy(t *testing.T, exporter sdktrace.SpanExporter, client *wireClient, spans []sdktrace.ReadOnlySpan) string {
	t.Helper()
	require.NoError(t, exporter.ExportSpans(t.Context(), spans))
	var request coltracepb.ExportTraceServiceRequest
	require.NoError(t, proto.Unmarshal(client.sent, &request))
	return protojson.Format(&request)
}

func TestOTLPExporterSendsTheSameAsTheExporterOfOpenTelemetry(t *testing.T) {
	t.Parallel()

	otherTypes := exporterSpans()
	otherTypes[1].Attributes = []attribute.KeyValue{attribute.IntSlice("ints", []int{1, 2})}
	otherResource := exporterSpans()[:2]
	otherResource[1].Resource = resource.Empty()

	for name, tc := range map[string]struct {
		spans   tracetest.SpanStubs
		encoded bool
	}{
		"all fields":                       {exporterSpans(), true},
		"one span without a resource":      {tracetest.SpanStubs{{Name: "a"}}, true},
		"an attribute type that is rare":   {otherTypes, false},
		"spans of two different resources": {otherResource, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spans := tc.spans.Snapshots()
			_, encoded := encodeResourceSpans(nil, spans)
			assert.Equal(t, tc.encoded, encoded)
			if name == "spans of two different resources" {
				// The exporter of OpenTelemetry sends the resources in a random order.
				return
			}

			var want, got wireClient
			reference, err := otlptrace.New(t.Context(), &want)
			require.NoError(t, err)
			exporter, err := newOTLPExporter(t.Context(), &got)
			require.NoError(t, err)
			for range 2 {
				assert.Equal(t, exportedBy(t, reference, &want, spans), exportedBy(t, exporter, &got, spans))
			}
		})
	}
}

func TestOTLPExporterReturnsTheSameErrors(t *testing.T) {
	t.Parallel()

	invalid := exporterSpans()
	invalid[0].Attributes = []attribute.KeyValue{attribute.String("invalid", "\xff")}
	for name, tc := range map[string]struct {
		client wireClient
		spans  tracetest.SpanStubs
	}{
		"the upload fails":                 {wireClient{err: errors.New("unavailable")}, exporterSpans()},
		"a string that is not valid UTF-8": {wireClient{}, invalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want, got := tc.client, tc.client
			reference, err := otlptrace.New(t.Context(), &want)
			require.NoError(t, err)
			exporter, err := newOTLPExporter(t.Context(), &got)
			require.NoError(t, err)
			wantErr := reference.ExportSpans(t.Context(), tc.spans.Snapshots())
			require.Error(t, wantErr)
			assert.EqualError(t, exporter.ExportSpans(t.Context(), tc.spans.Snapshots()), wantErr.Error())
		})
	}
}

func TestOTLPExporterUsesTheExporterOfOpenTelemetryForJSONAndItsOwnMetrics(t *testing.T) {
	for name, value := range map[string]string{
		"OTEL_EXPORTER_OTLP_PROTOCOL":        " http/json ",
		"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL": "http/json",
		"OTEL_GO_X_OBSERVABILITY":            "True",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			exporter, err := newOTLPExporter(t.Context(), &wireClient{})
			require.NoError(t, err)
			assert.IsType(t, &otlptrace.Exporter{}, exporter)
		})
	}
}

func BenchmarkOTLPExporter(b *testing.B) {
	var spans []sdktrace.ReadOnlySpan
	batch := exporterSpans()[2:].Snapshots()
	for range 64 {
		spans = append(spans, batch...)
	}
	reference, _ := otlptrace.New(b.Context(), &wireClient{})
	exporter, _ := newOTLPExporter(b.Context(), &wireClient{})
	for name, e := range map[string]sdktrace.SpanExporter{"opentelemetry": reference, "direct": exporter} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = e.ExportSpans(b.Context(), spans)
			}
		})
	}
}
