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
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// otlpExporter encodes spans directly to protobuf. The embedded exporter first copies every
// attribute into message types, which costs more than the encoding. It still gets the spans
// that encodeResourceSpans does not support, and its client sends the encoded ones.
type otlpExporter struct {
	*otlptrace.Exporter
	client otlptrace.Client
	// buf is reused. The SDK never calls ExportSpans concurrently, and the client copies the message.
	buf []byte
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
	b, ok := encodeResourceSpans(e.buf[:0], spans)
	if !ok {
		return e.Exporter.ExportSpans(ctx, spans)
	}
	e.buf = b
	// Protobuf writes unknown fields as they are, so the client sends the encoded message.
	encoded := &tracepb.ResourceSpans{}
	encoded.ProtoReflect().SetUnknown(b)
	return exportError(e.client.UploadTraces(ctx, []*tracepb.ResourceSpans{encoded}))
}

func exportError(err error) error {
	if err != nil {
		return fmt.Errorf("traces export: %w", err)
	}
	return nil
}

// otlpEncoder appends the fields of OTLP messages in the order of their numbers.
type otlpEncoder struct {
	b []byte
	// unsupported is set for input that only the exporter of OpenTelemetry handles.
	unsupported bool
	// attributesFrom and attributesTo are the distances of the attributes of the last span from its end.
	attributesFrom, attributesTo int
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

	e.resource(resource)
	for _, scope := range scopes {
		scopeSpans := e.begin(2)
		e.scope(scope)
		for _, s := range spans {
			if s.InstrumentationScope() == scope {
				start := e.begin(2)
				e.span(dataOf(s))
				e.end(start)
			}
		}
		e.string(3, scope.SchemaURL)
		e.end(scopeSpans)
	}
	e.string(3, resource.SchemaURL())
	return e.b, !e.unsupported
}

func (e *otlpEncoder) resource(r *resource.Resource) {
	if r != nil {
		start := e.begin(1)
		e.attributes(1, r.Attributes())
		e.end(start)
	}
}

func (e *otlpEncoder) scope(scope instrumentation.Scope) {
	if scope != (instrumentation.Scope{}) {
		start := e.begin(1)
		e.string(1, scope.Name)
		e.string(2, scope.Version)
		e.attributes(3, scope.Attributes.ToSlice())
		e.end(start)
	}
}

func (e *otlpEncoder) span(s *spanData) {
	spanContext, parent, optional := s.spanContext, s.parent, s.readOptional()
	traceID, spanID := spanContext.TraceID(), spanContext.SpanID()
	e.bytes(1, traceID[:])
	e.bytes(2, spanID[:])
	e.string(3, spanContext.TraceState().String())
	if id := parent.SpanID(); id.IsValid() {
		e.bytes(4, id[:])
	}
	e.string(5, s.name)
	e.varint(6, uint64(s.kind))
	e.fixed64(7, s.start.UnixNano())
	e.fixed64(8, s.end.UnixNano())
	from := len(e.b)
	e.spanAttributes(s)
	to := len(e.b)
	e.count(10, optional.droppedAttributes)
	for _, event := range optional.events {
		start := e.begin(11)
		e.fixed64(1, event.Time.UnixNano())
		e.string(2, event.Name)
		e.attributes(3, event.Attributes)
		e.count(4, event.DroppedAttributeCount)
		e.end(start)
	}
	e.count(12, optional.droppedEvents)
	for _, link := range optional.links {
		traceID, spanID := link.SpanContext.TraceID(), link.SpanContext.SpanID()
		start := e.begin(13)
		e.bytes(1, traceID[:])
		e.bytes(2, spanID[:])
		e.attributes(4, link.Attributes)
		e.count(5, link.DroppedAttributeCount)
		e.flags(6, link.SpanContext.TraceFlags(), link.SpanContext)
		e.end(start)
	}
	e.count(14, optional.droppedLinks)
	status := optional.status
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
	e.attributesFrom, e.attributesTo = len(e.b)-from, len(e.b)-to
}

func (e *otlpEncoder) attributes(field protowire.Number, attributes []attribute.KeyValue) {
	for i := range attributes {
		key, v := string(attributes[i].Key), attributes[i].Value
		if s := v.AsString(); v.Type() == attribute.STRING && field < 16 && len(key)+len(s) < 120 && key != "" {
			// Every length and tag has one byte. Most attributes are like this.
			e.unsupported = e.unsupported || !utf8.ValidString(key) || !utf8.ValidString(s)
			e.b = append(e.b, byte(field)<<3|2, byte(len(key)+len(s)+6), 1<<3|2, byte(len(key)))
			e.b = append(e.b, key...)
			e.b = append(e.b, 2<<3|2, byte(len(s)+2), 1<<3|2, byte(len(s)))
			e.b = append(e.b, s...)
			continue
		}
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

// decodedAttributes returns the attributes of an encoded span.
func decodedAttributes(b []byte) []attribute.KeyValue {
	s := &tracepb.Span{}
	if err := proto.Unmarshal(b, s); err != nil {
		return nil // The encoder wrote it.
	}
	attributes := make([]attribute.KeyValue, len(s.Attributes))
	for i, a := range s.Attributes {
		attributes[i].Key = attribute.Key(a.Key)
		switch v := a.Value.Value.(type) {
		case *commonpb.AnyValue_StringValue:
			attributes[i].Value = attribute.StringValue(v.StringValue)
		case *commonpb.AnyValue_BoolValue:
			attributes[i].Value = attribute.BoolValue(v.BoolValue)
		case *commonpb.AnyValue_IntValue:
			attributes[i].Value = attribute.Int64Value(v.IntValue)
		case *commonpb.AnyValue_DoubleValue:
			attributes[i].Value = attribute.Float64Value(v.DoubleValue)
		case *commonpb.AnyValue_ArrayValue:
			// The encoder supports no other lists.
			values := make([]string, len(v.ArrayValue.Values))
			for j, value := range v.ArrayValue.Values {
				values[j] = value.GetStringValue()
			}
			attributes[i].Value = attribute.StringSliceValue(values)
		}
	}
	return attributes
}

func dataOf(s sdktrace.ReadOnlySpan) *spanData {
	return &spanData{
		spanContext: s.SpanContext(), parent: s.Parent(), name: s.Name(), kind: s.SpanKind(), start: s.StartTime(), end: s.EndTime(),
		attributes: s.Attributes(), optional: &optionalSpanData{
			events: s.Events(), links: s.Links(), status: s.Status(),
			droppedAttributes: s.DroppedAttributes(), droppedEvents: s.DroppedEvents(), droppedLinks: s.DroppedLinks(),
		},
	}
}
