package trace

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protowire"
)

// otlpExporter encodes spans directly to protobuf. The embedded exporter first copies every
// attribute into message types, which costs more than the encoding. It still gets the spans
// that encodeResourceSpans does not support, and its client sends the encoded ones.
type otlpExporter struct {
	*otlptrace.Exporter
	client otlptrace.Client
	// size is the length of the last batch. The SDK never calls ExportSpans concurrently.
	size int
}

func newOTLPExporter(ctx context.Context, client otlptrace.Client) (sdktrace.SpanExporter, error) {
	exporter, err := otlptrace.New(ctx, client)
	if err != nil {
		return nil, err
	}
	// The clients count the spans for their own metrics, and JSON has no unknown fields.
	if strings.EqualFold(os.Getenv("OTEL_GO_X_OBSERVABILITY"), "true") {
		return exporter, nil
	}
	for _, name := range []string{"OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL"} {
		if strings.TrimSpace(os.Getenv(name)) == "http/json" {
			return exporter, nil
		}
	}
	return &otlpExporter{Exporter: exporter, client: client}, nil
}

func (e *otlpExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	b, ok := encodeResourceSpans(make([]byte, 0, e.size+e.size/8), spans)
	if !ok {
		return e.Exporter.ExportSpans(ctx, spans)
	}
	e.size = len(b)
	// Protobuf writes unknown fields as they are, so the client sends the encoded message.
	encoded := &tracepb.ResourceSpans{}
	encoded.ProtoReflect().SetUnknown(b)
	if err := e.client.UploadTraces(ctx, []*tracepb.ResourceSpans{encoded}); err != nil {
		return fmt.Errorf("traces export: %w", err)
	}
	return nil
}

// otlpEncoder appends the fields of OTLP messages in the order of their numbers.
type otlpEncoder struct {
	b []byte
	// unsupported is set for input that only the exporter of OpenTelemetry handles.
	unsupported bool
}

// encodeResourceSpans appends the fields of a ResourceSpans message. It returns false if
// it does not support one of the spans.
func encodeResourceSpans(b []byte, spans []sdktrace.ReadOnlySpan) ([]byte, bool) {
	if len(spans) == 0 {
		return b, false
	}
	e := otlpEncoder{b: b}
	resource := spans[0].Resource()
	var scopes []instrumentation.Scope
	for _, s := range spans {
		// A tracer provider has one resource.
		if s.Resource() != resource {
			return b, false
		}
		if scope := s.InstrumentationScope(); !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}

	if resource != nil {
		start := e.begin(1)
		e.attributes(1, resource.Attributes())
		e.end(start)
	}
	for _, scope := range scopes {
		scopeSpans := e.begin(2)
		if scope != (instrumentation.Scope{}) {
			start := e.begin(1)
			e.string(1, scope.Name)
			e.string(2, scope.Version)
			e.attributes(3, scope.Attributes.ToSlice())
			e.end(start)
		}
		for _, s := range spans {
			if s.InstrumentationScope() == scope {
				start := e.begin(2)
				e.span(s)
				e.end(start)
			}
		}
		e.string(3, scope.SchemaURL)
		e.end(scopeSpans)
	}
	e.string(3, resource.SchemaURL())
	return e.b, !e.unsupported
}

func (e *otlpEncoder) span(s sdktrace.ReadOnlySpan) {
	spanContext, parent := s.SpanContext(), s.Parent()
	traceID, spanID := spanContext.TraceID(), spanContext.SpanID()
	e.bytes(1, traceID[:])
	e.bytes(2, spanID[:])
	e.string(3, spanContext.TraceState().String())
	if id := parent.SpanID(); id.IsValid() {
		e.bytes(4, id[:])
	}
	e.string(5, s.Name())
	e.varint(6, uint64(s.SpanKind()))
	e.fixed64(7, s.StartTime().UnixNano())
	e.fixed64(8, s.EndTime().UnixNano())
	e.attributes(9, s.Attributes())
	e.count(10, s.DroppedAttributes())
	for _, event := range s.Events() {
		start := e.begin(11)
		e.fixed64(1, event.Time.UnixNano())
		e.string(2, event.Name)
		e.attributes(3, event.Attributes)
		e.count(4, event.DroppedAttributeCount)
		e.end(start)
	}
	e.count(12, s.DroppedEvents())
	for _, link := range s.Links() {
		traceID, spanID := link.SpanContext.TraceID(), link.SpanContext.SpanID()
		start := e.begin(13)
		e.bytes(1, traceID[:])
		e.bytes(2, spanID[:])
		e.attributes(4, link.Attributes)
		e.count(5, link.DroppedAttributeCount)
		e.flags(6, link.SpanContext.TraceFlags(), link.SpanContext)
		e.end(start)
	}
	e.count(14, s.DroppedLinks())
	status := s.Status()
	start := e.begin(15)
	e.string(2, status.Description)
	switch status.Code {
	case codes.Ok:
		e.varint(3, uint64(tracepb.Status_STATUS_CODE_OK))
	case codes.Error:
		e.varint(3, uint64(tracepb.Status_STATUS_CODE_ERROR))
	}
	e.end(start)
	e.flags(16, spanContext.TraceFlags(), parent)
}

func (e *otlpEncoder) attributes(field protowire.Number, attributes []attribute.KeyValue) {
	for i := range attributes {
		start := e.begin(field)
		e.string(1, string(attributes[i].Key))
		value := e.begin(2)
		e.value(attributes[i].Value)
		e.end(value)
		e.end(start)
	}
}

// value appends the fields of an AnyValue. These are written also if they are empty,
// because the field tells the type.
func (e *otlpEncoder) value(v attribute.Value) {
	switch v.Type() {
	case attribute.STRING:
		e.element(v.AsString())
	case attribute.BOOL:
		e.b = protowire.AppendTag(e.b, 2, protowire.VarintType)
		e.b = protowire.AppendVarint(e.b, protowire.EncodeBool(v.AsBool()))
	case attribute.INT64:
		e.b = protowire.AppendTag(e.b, 3, protowire.VarintType)
		e.b = protowire.AppendVarint(e.b, uint64(v.AsInt64()))
	case attribute.FLOAT64:
		e.b = protowire.AppendTag(e.b, 4, protowire.Fixed64Type)
		e.b = protowire.AppendFixed64(e.b, math.Float64bits(v.AsFloat64()))
	case attribute.STRINGSLICE:
		array := e.begin(5)
		for _, s := range v.AsStringSlice() {
			start := e.begin(1)
			e.element(s)
			e.end(start)
		}
		e.end(array)
	default:
		e.unsupported = true
	}
}

func (e *otlpEncoder) element(s string) {
	e.unsupported = e.unsupported || !utf8.ValidString(s)
	e.b = protowire.AppendTag(e.b, 1, protowire.BytesType)
	e.b = protowire.AppendString(e.b, s)
}

func (e *otlpEncoder) string(field protowire.Number, s string) {
	if s == "" {
		return
	}
	e.unsupported = e.unsupported || !utf8.ValidString(s)
	e.b = protowire.AppendTag(e.b, field, protowire.BytesType)
	e.b = protowire.AppendString(e.b, s)
}

func (e *otlpEncoder) bytes(field protowire.Number, v []byte) {
	e.b = protowire.AppendTag(e.b, field, protowire.BytesType)
	e.b = protowire.AppendBytes(e.b, v)
}

func (e *otlpEncoder) varint(field protowire.Number, v uint64) {
	e.b = protowire.AppendTag(e.b, field, protowire.VarintType)
	e.b = protowire.AppendVarint(e.b, v)
}

func (e *otlpEncoder) count(field protowire.Number, n int) {
	if n > 0 {
		e.varint(field, min(uint64(n), math.MaxUint32))
	}
}

func (e *otlpEncoder) fixed64(field protowire.Number, v int64) {
	if v > 0 {
		e.b = protowire.AppendTag(e.b, field, protowire.Fixed64Type)
		e.b = protowire.AppendFixed64(e.b, uint64(v))
	}
}

// flags appends the W3C trace flags and whether the parent is remote.
func (e *otlpEncoder) flags(field protowire.Number, flags oteltrace.TraceFlags, parent oteltrace.SpanContext) {
	v := uint32(flags) | uint32(tracepb.SpanFlags_SPAN_FLAGS_CONTEXT_HAS_IS_REMOTE_MASK)
	if parent.IsRemote() {
		v |= uint32(tracepb.SpanFlags_SPAN_FLAGS_CONTEXT_IS_REMOTE_MASK)
	}
	e.b = protowire.AppendTag(e.b, field, protowire.Fixed32Type)
	e.b = protowire.AppendFixed32(e.b, v)
}

// begin starts a message with one byte for its length, which is enough for most.
func (e *otlpEncoder) begin(field protowire.Number) int {
	e.b = append(protowire.AppendTag(e.b, field, protowire.BytesType), 0)
	return len(e.b)
}

func (e *otlpEncoder) end(start int) {
	length := len(e.b) - start
	if more := protowire.SizeVarint(uint64(length)) - 1; more > 0 {
		e.b = append(e.b, make([]byte, more)...)
		copy(e.b[start+more:], e.b[start:start+length])
	}
	protowire.AppendVarint(e.b[:start-1], uint64(length))
}
