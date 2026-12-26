package trace

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"runtime"
	rttrace "runtime/trace"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	oteltrace "go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/wundergraph/cosmo/router/pkg/trace/attributeprocessor"
)

// Provider creates the spans of the router. They have the same data as those of the SDK, which the
// embedded provider creates for modules, but are encoded when they end. The SDK keeps an object with
// a copy of all attributes for each span until the export, and builds a map to find duplicates.
type Provider struct {
	*sdktrace.TracerProvider
	recorder *recorder
	// samplesNothing is set if no processor ever gets a span.
	samplesNothing bool
	// changed is set when a module has registered a processor, which needs the spans of the router too,
	// or after a shutdown. The SDK has to create them then.
	changed atomic.Bool
}

// newProvider needs an SDK provider with one processor, a routerProcessor, that modules do not know yet.
// It is also the global provider, because modules assert its type to register a processor. A type of
// our own could tell us about the registration, but would break these modules.
func newProvider(sdk *sdktrace.TracerProvider, r *recorder) *Provider {
	if !findsSecondProcessor(sdk) {
		r = nil
	}
	return &Provider{TracerProvider: sdk, recorder: r}
}

// usesSDK returns true if the SDK has to create the span. It looks for processors of modules at every
// span, because a module can also register one during a request. Such a processor gets the spans that
// start later, but not the end of those that were open already, because these are not spans of the SDK.
func (p *Provider) usesSDK() bool {
	if p.changed.Load() {
		return true
	}
	if p.samplesNothing {
		if p.TracerProvider.ForceFlush(endedContext) == nil {
			return false
		}
	} else if hasOneProcessor(p.TracerProvider) {
		return false
	}
	p.changed.Store(true)
	return true
}

// endedContext ends a flush before the first processor. The SDK returns no error if there is none.
var endedContext = func() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}()

// hasOneProcessor returns true if routerProcessor is the only processor. There is none after a
// shutdown. The SDK has no function for it, but asks the context before it flushes each processor.
// The probe ends the flush before the second one, and routerProcessor ignores it, so that nothing is
// flushed.
func hasOneProcessor(sdk *sdktrace.TracerProvider) bool {
	probe := &secondProcessorProbe{Context: context.Background()}
	return sdk.ForceFlush(probe) == nil && probe.asked
}

// findsSecondProcessor tries hasOneProcessor on the provider that is used later. The order of the
// flush is not documented, so another version of the SDK can change it. The SDK creates all spans
// then, because modules would not get those of the router otherwise.
func findsSecondProcessor(sdk *sdktrace.TracerProvider) bool {
	var flushed flushCounter
	before := hasOneProcessor(sdk)
	sdk.RegisterSpanProcessor(&flushed)
	found := !hasOneProcessor(sdk)
	sdk.UnregisterSpanProcessor(&flushed)
	return before && found && hasOneProcessor(sdk) && flushed == 0
}

// flushCounter is a processor that must not be flushed.
type flushCounter int

func (*flushCounter) OnStart(context.Context, sdktrace.ReadWriteSpan) {}
func (*flushCounter) OnEnd(sdktrace.ReadOnlySpan)                     {}
func (*flushCounter) Shutdown(context.Context) error                  { return nil }
func (c *flushCounter) ForceFlush(context.Context) error              { *c++; return nil }

// secondProcessorProbe is a context that ends before a second processor is flushed.
type secondProcessorProbe struct {
	context.Context
	asked bool
}

var endedProbe = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

func (p *secondProcessorProbe) Done() <-chan struct{} {
	if p.asked {
		return endedProbe
	}
	p.asked = true
	return nil
}

func (p *secondProcessorProbe) Err() error { return context.Canceled }

// routerProcessor has all processors of the router, so that the SDK knows only one.
type routerProcessor []sdktrace.SpanProcessor

func (r routerProcessor) OnStart(ctx context.Context, s sdktrace.ReadWriteSpan) {
	for _, p := range r {
		p.OnStart(ctx, s)
	}
}

func (r routerProcessor) OnEnd(s sdktrace.ReadOnlySpan) {
	for _, p := range r {
		p.OnEnd(s)
	}
}

func (r routerProcessor) Shutdown(ctx context.Context) error {
	var err error
	for _, p := range r {
		err = errors.Join(err, p.Shutdown(ctx))
	}
	return err
}

func (r routerProcessor) ForceFlush(ctx context.Context) error {
	if _, ok := ctx.(*secondProcessorProbe); ok {
		return nil
	}
	var err error
	for _, p := range r {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err = errors.Join(err, p.ForceFlush(ctx))
	}
	return err
}

// TracerProvider is what the request path needs of a Provider.
type TracerProvider interface {
	oteltrace.TracerProvider
	ForceFlush(ctx context.Context) error
}

// NewUnsampledProvider creates a provider for a router without tracing.
func NewUnsampledProvider() *Provider {
	sampler := sdktrace.NeverSample()
	// It has no routerProcessor, because the SDK would return an error for it after the deadline of a shutdown.
	return &Provider{TracerProvider: sdktrace.NewTracerProvider(sdktrace.WithSampler(sampler)), recorder: &recorder{sampler: sampler}, samplesNothing: true}
}

// Tracer returns a tracer of the SDK if an exporter does not support encoded spans.
func (p *Provider) Tracer(name string, options ...oteltrace.TracerOption) oteltrace.Tracer {
	if p.recorder == nil {
		return p.TracerProvider.Tracer(name, options...)
	}
	sdk := p.TracerProvider.Tracer(name, options...)
	if _, ok := sdk.(noop.Tracer); ok {
		return sdk // The provider is shut down.
	}
	return &tracer{provider: p, recorder: p.recorder, sdk: sdk, scope: p.recorder.sdkSpan(name, func(oteltrace.Span) {}, options...).InstrumentationScope()}
}

// recorder has the settings of the tracer provider of the SDK.
type recorder struct {
	resource               *resource.Resource
	sampler                sdktrace.Sampler
	limits                 sdktrace.SpanLimits
	transformers           []attributeprocessor.AttributeTransformer
	batchers               []*otlpBatcher
	discardEndedAttributes bool
	// processors get spans as those of the SDK, for the exporters of tests.
	processors []sdktrace.SpanProcessor
}

type tracer struct {
	embedded.Tracer
	provider *Provider
	recorder *recorder
	sdk      oteltrace.Tracer
	scope    instrumentation.Scope
}

func (t *tracer) Start(ctx context.Context, name string, options ...oteltrace.SpanStartOption) (context.Context, oteltrace.Span) {
	if t.provider.usesSDK() {
		return t.sdk.Start(ctx, name, options...)
	}
	config := oteltrace.NewSpanStartConfig(options...)
	if ctx == nil {
		ctx = context.Background()
	}
	return t.start(ctx, name, &config, config.Attributes())
}

// StartSpan starts a span without the copies of the attributes that trace.WithAttributes needs. It does
// not keep them.
func StartSpan(ctx context.Context, t oteltrace.Tracer, name string, kind oteltrace.SpanKind, attributes []attribute.KeyValue) (context.Context, oteltrace.Span) {
	if ctx == nil {
		ctx = context.Background()
	}
	kind = oteltrace.ValidateSpanKind(kind)
	if t, ok := t.(*tracer); ok && !t.provider.usesSDK() {
		return t.start(ctx, name, spanConfigs[kind], attributes)
	}
	return t.Start(ctx, name, oteltrace.WithSpanKind(kind), oteltrace.WithAttributes(attributes...))
}

var spanConfigs = func() (configs [oteltrace.SpanKindConsumer + 1]*oteltrace.SpanConfig) {
	for kind := range configs {
		config := oteltrace.NewSpanStartConfig(oteltrace.WithSpanKind(oteltrace.SpanKind(kind)))
		configs[kind] = &config
	}
	return configs
}()

func (t *tracer) start(ctx context.Context, name string, config *oteltrace.SpanConfig, attributes []attribute.KeyValue) (context.Context, oteltrace.Span) {
	var parent oteltrace.SpanContext
	var local *span
	current := oteltrace.SpanFromContext(ctx)
	if s, ok := current.(*span); ok {
		s.addChild()
	}
	if !config.NewRoot() {
		parent = current.SpanContext()
		// The sampler of another provider can decide differently.
		if s, ok := current.(*span); ok && s.tracer.provider == t.provider {
			local = s
		}
	}

	spanContext := oteltrace.SpanContextConfig{TraceID: parent.TraceID(), TraceFlags: parent.TraceFlags(), TraceState: parent.TraceState()}
	for !spanContext.TraceID.IsValid() {
		binary.NativeEndian.PutUint64(spanContext.TraceID[:8], rand.Uint64())
		binary.NativeEndian.PutUint64(spanContext.TraceID[8:], rand.Uint64())
	}
	for !spanContext.SpanID.IsValid() {
		binary.NativeEndian.PutUint64(spanContext.SpanID[:], rand.Uint64())
	}
	if t.provider.samplesNothing {
		return t.startUnsampled(ctx, spanContext)
	}
	// The samplers decide by the trace ID or the parent, so they record every child of a recorded span.
	if local == nil {
		samplingContext := ctx
		if config.NewRoot() {
			samplingContext = oteltrace.ContextWithSpanContext(ctx, oteltrace.SpanContext{})
		}
		result := t.recorder.sampler.ShouldSample(sdktrace.SamplingParameters{
			ParentContext: samplingContext, TraceID: spanContext.TraceID, Name: name, Kind: config.SpanKind(), Attributes: attributes, Links: config.Links(),
		})
		spanContext.TraceState = result.Tracestate
		if result.Decision != sdktrace.RecordAndSample {
			return t.startUnsampled(ctx, spanContext)
		}
	}
	spanContext.TraceFlags |= oteltrace.FlagsSampled

	s := &span{tracer: t}
	s.data = spanData{
		spanContext: oteltrace.NewSpanContext(spanContext), parent: parent, name: name,
		kind: oteltrace.ValidateSpanKind(config.SpanKind()), start: config.Timestamp(),
	}
	if s.data.start.IsZero() {
		s.data.start = time.Now()
	}
	s.SetAttributes(attributes...)
	for _, link := range config.Links() {
		s.AddLink(link)
	}
	ctx = oteltrace.ContextWithSpan(ctx, s)
	if rttrace.IsEnabled() {
		var task *rttrace.Task
		ctx, task = rttrace.NewTask(ctx, name)
		s.endTask = task.End
	}
	return ctx, s
}

// startUnsampled returns a span that only has a context, which logs, propagators and modules read.
func (t *tracer) startUnsampled(ctx context.Context, spanContext oteltrace.SpanContextConfig) (context.Context, oteltrace.Span) {
	spanContext.TraceFlags &^= oteltrace.FlagsSampled
	var s oteltrace.Span = unsampledSpan{provider: t.provider, spanContext: oteltrace.NewSpanContext(spanContext)}
	return oteltrace.ContextWithSpan(ctx, s), s
}

// unsampledSpan passes the context of the trace on, but records nothing.
type unsampledSpan struct {
	noop.Span
	provider    *Provider
	spanContext oteltrace.SpanContext
}

func (s unsampledSpan) SpanContext() oteltrace.SpanContext       { return s.spanContext }
func (s unsampledSpan) TracerProvider() oteltrace.TracerProvider { return s.provider.TracerProvider }

// spanData is what an exporter needs of a span.
type spanData struct {
	spanContext, parent oteltrace.SpanContext
	name                string
	kind                oteltrace.SpanKind
	start, end          time.Time
	attributes          []attribute.KeyValue
	shared              sharedOfSpan
	children            int
	// optional is nil for most spans, so that they need less memory.
	optional *optionalSpanData
}

type optionalSpanData struct {
	events                                         []sdktrace.Event
	links                                          []sdktrace.Link
	status                                         sdktrace.Status
	droppedAttributes, droppedEvents, droppedLinks int
}

var noOptionalSpanData optionalSpanData

// readOptional returns data that must not be changed.
func (d *spanData) readOptional() *optionalSpanData {
	if d.optional == nil {
		return &noOptionalSpanData
	}
	return d.optional
}

func (d *spanData) changeOptional() *optionalSpanData {
	if d.optional == nil {
		d.optional = &optionalSpanData{}
	}
	return d.optional
}

type span struct {
	*privateMethods
	tracer *tracer

	mu    sync.Mutex
	ended bool
	data  spanData
	// compacted is set at the limit of attributes, when no key is there twice.
	compacted bool
	// buffer is the memory of the attributes. It is reused after the end, and encoded replaces it then.
	buffer *[]attribute.KeyValue
	// encoded has the attributes as in the export. A module can still read them after the end, but a
	// slice of them would cost the garbage collector much more for all requests that nobody reads.
	encoded []byte
	endTask func()
}

// privateMethods has the private methods of the interfaces. A span implements all others, so its pointer
// is always nil.
type privateMethods struct {
	embedded.Span
	sdktrace.ReadOnlySpan
}

// Modules can read the span of the context with the types of the SDK.
var _ sdktrace.ReadWriteSpan = (*span)(nil)

func (s *span) SpanContext() oteltrace.SpanContext       { return s.data.spanContext }
func (s *span) TracerProvider() oteltrace.TracerProvider { return s.tracer.provider.TracerProvider }

func (s *span) Parent() oteltrace.SpanContext                   { return s.data.parent }
func (s *span) SpanKind() oteltrace.SpanKind                    { return s.data.kind }
func (s *span) StartTime() time.Time                            { return s.data.start }
func (s *span) Resource() *resource.Resource                    { return s.tracer.recorder.resource }
func (s *span) InstrumentationScope() instrumentation.Scope     { return s.tracer.scope }
func (s *span) InstrumentationLibrary() instrumentation.Library { return s.tracer.scope }
func (s *span) Name() string                                    { return read(s, func(d *spanData) string { return d.name }) }
func (s *span) EndTime() time.Time                              { return read(s, func(d *spanData) time.Time { return d.end }) }
func (s *span) Status() sdktrace.Status {
	return read(s, func(d *spanData) sdktrace.Status { return d.readOptional().status })
}
func (s *span) Events() []sdktrace.Event {
	return read(s, func(d *spanData) []sdktrace.Event { return slices.Clone(d.readOptional().events) })
}
func (s *span) Links() []sdktrace.Link {
	return read(s, func(d *spanData) []sdktrace.Link { return slices.Clone(d.readOptional().links) })
}
func (s *span) DroppedAttributes() int {
	return read(s, func(d *spanData) int { return d.readOptional().droppedAttributes })
}
func (s *span) DroppedEvents() int {
	return read(s, func(d *spanData) int { return d.readOptional().droppedEvents })
}
func (s *span) DroppedLinks() int {
	return read(s, func(d *spanData) int { return d.readOptional().droppedLinks })
}

// ChildSpanCount does not have the children that a module started with the SDK, which counts them only
// for its own spans. The other way around, its spans do not count children of the router.
func (s *span) ChildSpanCount() int { return read(s, func(d *spanData) int { return d.children }) }

func (s *span) Attributes() []attribute.KeyValue {
	return read(s, func(d *spanData) []attribute.KeyValue {
		if s.encoded != nil {
			return decodedAttributes(s.encoded)
		}
		// The exporters read the attributes after the end without the lock.
		if s.ended {
			return d.exportedAttributes()
		}
		s.copyShared()
		s.compactAttributes()
		return slices.Clone(d.attributes)
	})
}

func read[T any](s *span, get func(d *spanData) T) T {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(&s.data)
}

func (s *span) IsRecording() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.ended
}

func (s *span) addChild() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.data.children++
	}
}

func (s *span) SetName(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.data.name = name
	}
}

func (s *span) SetStatus(code codes.Code, description string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended || code == codes.Unset || s.data.readOptional().status.Code > code {
		return
	}
	if code != codes.Error {
		description = ""
	}
	s.data.changeOptional().status = sdktrace.Status{Code: code, Description: description}
}

func (s *span) SetAttributes(attributes ...attribute.KeyValue) {
	if len(attributes) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	if n := s.data.shared.count(); n > 0 && len(s.data.attributes)+n+len(attributes) > s.tracer.recorder.limits.AttributeCountLimit {
		s.copyShared()
	}
	s.setAttributes(attributes)
}

// setAttributes must be called with the lock.
func (s *span) setAttributes(attributes []attribute.KeyValue) {
	r := s.tracer.recorder
	limit := r.limits.AttributeCountLimit
	if s.data.attributes == nil {
		s.buffer = attributeBuffers.Get().(*[]attribute.KeyValue)
		s.data.attributes = (*s.buffer)[:0]
	}
	for i := range attributes {
		a := attributes[i]
		if !a.Valid() {
			s.data.changeOptional().droppedAttributes++
			continue
		}
		if a.Value.Type() != attribute.STRING || len(a.Value.AsString()) > r.limits.AttributeValueLengthLimit {
			a = r.limitedValue(a)
		}
		if len(s.data.attributes) == limit && !s.makeRoom(a) {
			continue
		}
		s.data.attributes = append(s.data.attributes, a)
	}
}

// makeRoom returns false if a does not have to be added at the limit, because it replaces a value or
// is dropped.
func (s *span) makeRoom(a attribute.KeyValue) bool {
	if !s.compacted {
		s.compactAttributes()
		s.compacted = len(s.data.attributes) == s.tracer.recorder.limits.AttributeCountLimit
	}
	if !s.compacted {
		return true
	}
	for i := range s.data.attributes {
		if s.data.attributes[i].Key == a.Key {
			s.data.attributes[i].Value = a.Value
			return false
		}
	}
	s.data.changeOptional().droppedAttributes++
	return false
}

// limitedValue does the same as the SDK. Spans of the router have none of the types that need it.
func (r *recorder) limitedValue(a attribute.KeyValue) attribute.KeyValue {
	switch a.Value.Type() {
	case attribute.BOOL, attribute.INT64, attribute.FLOAT64, attribute.BOOLSLICE, attribute.INT64SLICE, attribute.FLOAT64SLICE:
		return a
	case attribute.STRING, attribute.STRINGSLICE:
		a.Value = truncateValue(a.Value, r.limits.AttributeValueLengthLimit)
		return a
	default:
		return r.sdkSpan("", func(s oteltrace.Span) { s.SetAttributes(a) }).Attributes()[0]
	}
}

// sdkSpan returns a span that is not exported, after the change. The code of the SDK that changes scopes and nested
// attributes is private.
func (r *recorder) sdkSpan(scope string, change func(oteltrace.Span), options ...oteltrace.TracerOption) sdktrace.ReadOnlySpan {
	sdk := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithRawSpanLimits(r.limits), sdktrace.WithSpanProcessor(routerProcessor{}))
	_, s := sdk.Tracer(scope, options...).Start(context.Background(), "")
	change(s)
	s.End()
	return s.(sdktrace.ReadOnlySpan)
}

func hasNestedValues(attributes []attribute.KeyValue) bool {
	return slices.ContainsFunc(attributes, func(a attribute.KeyValue) bool {
		return a.Value.Type() == attribute.MAP || a.Value.Type() == attribute.SLICE
	})
}

// compactAttributes removes all but the last value of a key, which gets the position of the first one.
func (s *span) compactAttributes() {
	all := s.data.attributes
	kept := all[:0]
	// Most keys differ in their length or last byte, so that this finds most of the new ones.
	var seen uint64
	positions := s.data.shared.used()
next:
	for i := range all {
		a := &all[i]
		for j := range positions {
			if positions[j].at == int32(i) {
				positions[j].at = int32(len(kept))
			}
		}
		bit := keyBit(a.Key)
		if seen&bit != 0 {
			for j := range kept {
				if kept[j].Key == a.Key {
					kept[j].Value = a.Value
					continue next
				}
			}
		}
		seen |= bit
		kept = append(kept, *a)
	}
	for j := range positions {
		if positions[j].at == int32(len(all)) {
			positions[j].at = int32(len(kept))
		}
	}
	clear(all[len(kept):])
	s.data.attributes = kept
}

func keyBit(key attribute.Key) uint64 {
	return 1 << ((uint(len(key))*7 + uint(key[len(key)-1])) % 64)
}

func (s *span) RecordError(err error, options ...oteltrace.EventOption) {
	if err == nil || !s.IsRecording() {
		return
	}
	// The lock must not be held, because the text of an error can use the span.
	options = append(options, oteltrace.WithAttributes(semconv.ExceptionType(typeName(err)), semconv.ExceptionMessage(err.Error())))
	config := oteltrace.NewEventConfig(options...)
	s.AddEvent(semconv.ExceptionEventName, withStackTrace(options, config.StackTrace())...)
}

func withStackTrace(options []oteltrace.EventOption, enabled bool) []oteltrace.EventOption {
	if !enabled {
		return options
	}
	stack := make([]byte, 2048)
	return append(options, oteltrace.WithAttributes(semconv.ExceptionStacktrace(string(stack[:runtime.Stack(stack, false)]))))
}

func typeName(v any) string {
	t := reflect.TypeOf(v)
	if t.PkgPath() == "" && t.Name() == "" {
		return t.String()
	}
	return t.PkgPath() + "." + t.Name()
}

func (s *span) AddEvent(name string, options ...oteltrace.EventOption) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.addEvent(name, options...)
	}
}

// addEvent must be called with the lock.
func (s *span) addEvent(name string, options ...oteltrace.EventOption) {
	config := oteltrace.NewEventConfig(options...)
	event := sdktrace.Event{Name: name, Attributes: config.Attributes(), Time: config.Timestamp()}
	limits := &s.tracer.recorder.limits
	event.Attributes, event.DroppedAttributeCount = limited(event.Attributes, limits.AttributePerEventCountLimit)
	if hasNestedValues(event.Attributes) {
		event.Attributes = s.tracer.recorder.sdkSpan("", func(s oteltrace.Span) {
			s.AddEvent(name, oteltrace.WithAttributes(event.Attributes...))
		}).Events()[0].Attributes
	}
	o := s.data.changeOptional()
	o.events, o.droppedEvents = appendEvicting(o.events, event, limits.EventCountLimit, o.droppedEvents)
}

func (s *span) AddLink(link oteltrace.Link) {
	if !link.SpanContext.IsValid() && len(link.Attributes) == 0 && link.SpanContext.TraceState().Len() == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	limits := &s.tracer.recorder.limits
	l := sdktrace.Link{SpanContext: link.SpanContext}
	l.Attributes, l.DroppedAttributeCount = limited(link.Attributes, limits.AttributePerLinkCountLimit)
	// The caller can change its slice.
	l.Attributes = slices.Clone(l.Attributes)
	if hasNestedValues(l.Attributes) {
		l.Attributes = s.tracer.recorder.sdkSpan("", func(s oteltrace.Span) {
			s.AddLink(oteltrace.Link{SpanContext: link.SpanContext, Attributes: l.Attributes})
		}).Links()[0].Attributes
	}
	o := s.data.changeOptional()
	o.links, o.droppedLinks = appendEvicting(o.links, l, limits.LinkCountLimit, o.droppedLinks)
}

func limited(attributes []attribute.KeyValue, limit int) ([]attribute.KeyValue, int) {
	if len(attributes) <= limit {
		return attributes, 0
	}
	// The others must not stay in memory.
	return slices.Clone(attributes[:limit]), len(attributes) - limit
}

// appendEvicting drops the oldest value at the limit.
func appendEvicting[T any](values []T, v T, limit, dropped int) ([]T, int) {
	if len(values) == limit {
		return append(slices.Delete(values, 0, 1), v), dropped + 1
	}
	return append(values, v), dropped
}

func (s *span) End(options ...oteltrace.SpanEndOption) {
	end := s.data.start.Add(time.Since(s.data.start))
	if !s.IsRecording() {
		return
	}
	config := oteltrace.NewSpanEndConfig(options...)
	if recovered := recover(); recovered != nil {
		// Record but don't stop the panic.
		defer panic(recovered)
		s.AddEvent(semconv.ExceptionEventName, withStackTrace([]oteltrace.EventOption{
			oteltrace.WithAttributes(semconv.ExceptionType(typeName(recovered)), semconv.ExceptionMessage(fmt.Sprint(recovered))),
		}, config.StackTrace())...)
	}

	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	if timestamp := config.Timestamp(); !timestamp.IsZero() {
		end = timestamp
	}
	s.data.end = end
	s.ended = true
	if s.data.replacesShared() {
		s.copyShared()
	}
	s.compactAttributes()
	r := s.tracer.recorder
	r.transform(&s.data)
	s.mu.Unlock()

	// The data does not change after the end. Exporters can call methods of the span, which need the lock.
	if s.endTask != nil {
		s.endTask()
	}
	if len(r.processors) > 0 {
		snapshot := s.data.snapshot(r.resource, s.tracer.scope)
		for _, p := range r.processors {
			p.OnEnd(snapshot)
		}
	}
	var encoded []byte
	if len(r.batchers) > 0 {
		e := spanEncoders.Get().(*otlpEncoder)
		defer e.release()
		attributes := e.batchedSpan(&s.data)
		for _, b := range r.batchers {
			b.add(&s.data, s.tracer.scope, e)
		}
		if !r.discardEndedAttributes && !e.unsupported {
			encoded = slices.Clone(attributes)
		}
	}
	if s.buffer == nil || encoded == nil && !r.discardEndedAttributes {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.encoded = encoded
	// The buffer must not keep values of this request.
	clear(s.data.attributes)
	*s.buffer = s.data.attributes[:0]
	attributeBuffers.Put(s.buffer)
	s.buffer, s.data.attributes, s.data.shared = nil, nil, sharedOfSpan{}
}

var attributeBuffers = sync.Pool{New: func() any {
	b := make([]attribute.KeyValue, 0, 48)
	return &b
}}

// transform does the same as the processors of the SDK provider.
func (r *recorder) transform(d *spanData) {
	for i := range d.attributes {
		a := &d.attributes[i]
		a.Key = oldSemconvKey(a.Key, d.kind)
		r.transformValue(a)
	}
}

func (r *recorder) transformValue(a *attribute.KeyValue) {
	for _, transform := range r.transformers {
		if v, replace := transform(*a); replace {
			a.Value = v
			break
		}
	}
}

func truncateValue(v attribute.Value, limit int) attribute.Value {
	switch v.Type() {
	case attribute.STRING:
		return attribute.StringValue(truncateString(v.AsString(), limit))
	case attribute.STRINGSLICE:
		values := v.AsStringSlice()
		for i := range values {
			values[i] = truncateString(values[i], limit)
		}
		return attribute.StringSliceValue(values)
	default:
		return v
	}
}

// truncateString limits the number of characters. Invalid characters are removed from strings that
// are longer in bytes.
func truncateString(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	b := make([]byte, 0, min(len(s), limit*utf8.UTFMax))
	for i := 0; i < len(s) && limit > 0; {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r != utf8.RuneError || size > 1 {
			b = append(b, s[i:i+size]...)
			limit--
		}
		i += size
	}
	return string(b)
}

// snapshot copies the span for the SDK.
func (d *spanData) snapshot(r *resource.Resource, scope instrumentation.Scope) sdktrace.ReadOnlySpan {
	o := d.readOptional()
	return tracetest.SpanStub{
		Name: d.name, SpanContext: d.spanContext, Parent: d.parent, SpanKind: d.kind, StartTime: d.start, EndTime: d.end,
		Attributes: d.exportedAttributes(), Events: o.events, Links: o.links, Status: o.status,
		DroppedAttributes: o.droppedAttributes, DroppedEvents: o.droppedEvents, DroppedLinks: o.droppedLinks,
		ChildSpanCount: d.children,
		Resource:       r, InstrumentationScope: scope,
	}.Snapshot()
}
