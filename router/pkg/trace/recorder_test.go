package trace

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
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
	"go.uber.org/zap"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/wundergraph/cosmo/router/pkg/trace/attributeprocessor"
)

type collectingClient struct {
	// The recorder and the SDK export at the same time.
	mu       sync.Mutex
	requests []*coltracepb.ExportTraceServiceRequest
}

func (c *collectingClient) Start(context.Context) error { return nil }
func (c *collectingClient) Stop(context.Context) error  { return nil }
func (c *collectingClient) UploadTraces(_ context.Context, spans []*tracepb.ResourceSpans) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, err := proto.Marshal(&coltracepb.ExportTraceServiceRequest{ResourceSpans: spans})
	if err != nil {
		return err
	}
	r := &coltracepb.ExportTraceServiceRequest{}
	c.requests = append(c.requests, r)
	return proto.Unmarshal(b, r)
}

func (c *collectingClient) spans() int {
	n := 0
	for _, batch := range c.batches() {
		n += batch
	}
	return n
}

// batches returns the number of spans of each upload.
func (c *collectingClient) batches() []int {
	var batches []int
	for _, r := range c.requests {
		n := 0
		for _, resourceSpans := range r.ResourceSpans {
			for _, scope := range resourceSpans.ScopeSpans {
				n += len(scope.Spans)
			}
		}
		batches = append(batches, n)
	}
	return batches
}

// testProvider returns a provider with the settings of the router. The recorder is not used for sdk.
func testProvider(t testing.TB, client otlptrace.Client, sdk bool, samplers ...sdktrace.Sampler) *Provider {
	t.Helper()
	samplers = append(samplers, sdktrace.ParentBased(sdktrace.TraceIDRatioBased(1)))
	r := resource.NewWithAttributes("https://example.com/resource", attribute.String("service.name", "router"))
	limits := sdktrace.SpanLimits{AttributeValueLengthLimit: 3072, AttributeCountLimit: 128, EventCountLimit: 128, LinkCountLimit: 128, AttributePerEventCountLimit: 128, AttributePerLinkCountLimit: 128}
	redact, err := attributeprocessor.RedactKeys(SensitiveAttributes, attributeprocessor.Redact)
	require.NoError(t, err)
	transformers := []attributeprocessor.AttributeTransformer{redact, attributeprocessor.SanitizeUTF8(&attributeprocessor.SanitizeUTF8Config{Enabled: true}, zap.NewNop())}
	exporter, err := newOTLPExporter(t.Context(), client)
	require.NoError(t, err)
	opts := []sdktrace.TracerProviderOption{
		sdktrace.WithRawSpanLimits(limits), sdktrace.WithResource(r), sdktrace.WithSampler(samplers[0]),
		sdktrace.WithSpanProcessor(&semconvProcessor{}), attributeprocessor.NewAttributeProcessorOption(transformers...),
	}
	if sdk {
		p := &Provider{TracerProvider: sdktrace.NewTracerProvider(append(opts, sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(time.Hour)))...)}
		t.Cleanup(func() { _ = p.Shutdown(context.Background()) })
		return p
	}
	batcher := newOTLPBatcher(exporter.(*otlpExporter), r, time.Hour, time.Minute, nil)
	p := newProvider(sdktrace.NewTracerProvider(append(opts[:3:3], sdktrace.WithSpanProcessor(routerProcessor{&semconvProcessor{}, attributeprocessor.NewAttributeProcessor(transformers...), batcher}))...),
		&recorder{resource: r, sampler: samplers[0], limits: limits, transformers: transformers, batchers: []*otlpBatcher{batcher}})
	t.Cleanup(func() { _ = p.Shutdown(context.Background()) })
	require.NotNil(t, p.recorder, "the SDK flushes in another way, so that hasSecondProcessor needs a change")
	return p
}

// recordExamples uses everything of the span API, with fixed times.
func recordExamples(p oteltrace.TracerProvider) {
	at := func(ms int) time.Time { return time.Unix(1700000000, 0).Add(time.Duration(ms) * time.Millisecond) }
	server := p.Tracer("server", oteltrace.WithInstrumentationVersion("1"), oteltrace.WithSchemaURL("https://example.com/schema"))
	other := p.Tracer("other", oteltrace.WithInstrumentationAttributes(attribute.String("scope", "attribute")))
	state, _ := oteltrace.ParseTraceState("vendor=value")
	remote := oteltrace.NewSpanContext(oteltrace.SpanContextConfig{TraceID: oteltrace.TraceID{1}, SpanID: oteltrace.SpanID{2}, TraceFlags: oteltrace.FlagsSampled, TraceState: state, Remote: true})

	ctx, root := server.Start(oteltrace.ContextWithSpanContext(context.Background(), remote), "root", oteltrace.WithTimestamp(at(0)), oteltrace.WithSpanKind(oteltrace.SpanKindServer),
		oteltrace.WithAttributes(attribute.String("server.address", "localhost"), attribute.String("http.request.method", "POST"), attribute.String("network.peer.address", "10.0.0.1"), attribute.String("a", "first"), attribute.Int("b", 1)))
	root.SetAttributes(attribute.String("a", "second"), attribute.Bool("c", true), attribute.String("", "invalid"))
	root.SetAttributes(attribute.String("long", strings.Repeat("ü", 4000)), attribute.String("utf8", "a\xffb"), attribute.Float64("f", 1.5), attribute.StringSlice("s", []string{"x", strings.Repeat("y", 4000)}))

	_, client := other.Start(ctx, "client", oteltrace.WithTimestamp(at(1)), oteltrace.WithSpanKind(oteltrace.SpanKindClient),
		oteltrace.WithAttributes(attribute.String("server.address", "products"), attribute.Int("server.port", 80)), oteltrace.WithLinks(oteltrace.Link{SpanContext: remote, Attributes: []attribute.KeyValue{attribute.Int("l", 1)}}))
	client.SetName("renamed")
	client.RecordError(errors.New("failed"), oteltrace.WithTimestamp(at(2)))
	client.AddEvent("event", oteltrace.WithTimestamp(at(2)), oteltrace.WithAttributes(attribute.Int("e", 1)))
	client.SetStatus(codes.Error, "failed")
	client.SetStatus(codes.Unset, "ignored")
	client.End(oteltrace.WithTimestamp(at(3)))
	client.SetAttributes(attribute.Bool("too late", true))
	client.End()

	_, many := other.Start(ctx, "many", oteltrace.WithTimestamp(at(1)))
	for i := range 200 {
		many.SetAttributes(attribute.Int(strings.Repeat("k", i+1), i), attribute.Int("k", -i))
		many.AddEvent("event", oteltrace.WithTimestamp(at(i)))
	}
	many.End(oteltrace.WithTimestamp(at(4)))

	_, bytes := other.Start(ctx, "unsupported", oteltrace.WithTimestamp(at(1)))
	bytes.SetAttributes(attribute.IntSlice("ints", []int{1, 2}))
	bytes.End(oteltrace.WithTimestamp(at(4)))

	func() {
		defer func() { _ = recover() }()
		_, panicking := server.Start(ctx, "panic", oteltrace.WithTimestamp(at(1)))
		defer panicking.End(oteltrace.WithTimestamp(at(5)))
		panic("stop")
	}()
	root.SetStatus(codes.Ok, "ignored")
	root.End(oteltrace.WithTimestamp(at(6)))

	_, unsampled := other.Start(oteltrace.ContextWithSpanContext(context.Background(), remote.WithTraceFlags(0)), "unsampled")
	unsampled.End()
}

// normalized returns all spans as JSON by name. Random IDs are replaced by the name of the span.
func normalized(t *testing.T, requests []*coltracepb.ExportTraceServiceRequest) map[string]string {
	t.Helper()
	names := map[string]string{}
	each := func(f func(r *tracepb.ResourceSpans, scope *tracepb.ScopeSpans, s *tracepb.Span)) {
		for _, request := range requests {
			for _, r := range request.ResourceSpans {
				for _, scope := range r.ScopeSpans {
					for _, s := range scope.Spans {
						f(r, scope, s)
					}
				}
			}
		}
	}
	each(func(_ *tracepb.ResourceSpans, _ *tracepb.ScopeSpans, s *tracepb.Span) {
		names[string(s.SpanId)] = s.Name
	})
	spans := map[string]string{}
	each(func(r *tracepb.ResourceSpans, scope *tracepb.ScopeSpans, s *tracepb.Span) {
		require.Len(t, s.SpanId, 8)
		s.SpanId = []byte(s.Name)
		if name, ok := names[string(s.ParentSpanId)]; ok {
			s.ParentSpanId = []byte(name)
		}
		for _, e := range s.Events {
			if e.Name == "exception" {
				e.TimeUnixNano = 0
			}
		}
		b, err := protojson.Marshal(&tracepb.ResourceSpans{Resource: r.Resource, SchemaUrl: r.SchemaUrl, ScopeSpans: []*tracepb.ScopeSpans{{Scope: scope.Scope, SchemaUrl: scope.SchemaUrl, Spans: []*tracepb.Span{s}}}})
		require.NoError(t, err)
		require.NotContains(t, spans, s.Name)
		spans[s.Name] = strings.ReplaceAll(string(b), " ", "")
	})
	return spans
}

func TestRecordedSpansAreExportedWithTheSameDataAsThoseOfTheSDK(t *testing.T) {
	export := func(sdk bool) map[string]string {
		client := &collectingClient{}
		p := testProvider(t, client, sdk)
		recordExamples(p)
		// A module uses the SDK, also inside of a span of the router.
		ctx, parent := p.Tracer("server").Start(context.Background(), "parent", oteltrace.WithTimestamp(time.Unix(1, 0)))
		parent.SpanContext()
		_, module := p.TracerProvider.Tracer("module").Start(ctx, "module", oteltrace.WithTimestamp(time.Unix(2, 0)))
		module.End(oteltrace.WithTimestamp(time.Unix(3, 0)))
		parent.End(oteltrace.WithTimestamp(time.Unix(4, 0)))
		require.NoError(t, p.Shutdown(t.Context()))
		spans := normalized(t, client.requests)
		for _, name := range []string{"parent", "module"} {
			_, rest, _ := strings.Cut(spans[name], `"spanId"`)
			spans[name] = rest
		}
		return spans
	}
	want := export(true)
	require.Len(t, want, 7)
	assert.Equal(t, want, export(false))
}

func TestEverySpanIsExportedOnceWhenManyRequestsEndSpansAtTheSameTime(t *testing.T) {
	client := &collectingClient{}
	p := testProvider(t, client, false)
	done := make(chan struct{})
	for range 8 {
		go func() {
			tracer := p.Tracer("server")
			for range 200 {
				_, s := tracer.Start(context.Background(), "span")
				s.End()
			}
			done <- struct{}{}
		}()
	}
	for range 8 {
		<-done
	}
	require.NoError(t, p.ForceFlush(t.Context()))
	assert.Equal(t, 1600, client.spans())
	require.NoError(t, p.Shutdown(t.Context()))
	assert.Equal(t, 1600, client.spans())
}

func TestTheSameTracesAreSampledAsByTheSDK(t *testing.T) {
	ratio := sdktrace.TraceIDRatioBased(0.3)
	for name, tc := range map[string]struct {
		sampler sdktrace.Sampler
		parent  func(i int) oteltrace.TraceFlags
		remote  bool
	}{
		"ratio without a parent decision":          {ratio, func(int) oteltrace.TraceFlags { return oteltrace.FlagsSampled }, true},
		"parent based with a remote parent":        {sdktrace.ParentBased(ratio), func(i int) oteltrace.TraceFlags { return oteltrace.TraceFlags(i % 2) }, true},
		"parent based with a parent of the router": {sdktrace.ParentBased(ratio), func(i int) oteltrace.TraceFlags { return oteltrace.TraceFlags(i % 2) }, false},
		"never":  {sdktrace.NeverSample(), func(int) oteltrace.TraceFlags { return oteltrace.FlagsSampled }, true},
		"always": {sdktrace.AlwaysSample(), func(int) oteltrace.TraceFlags { return 0 }, true},
	} {
		t.Run(name, func(t *testing.T) {
			sampled := func(sdk bool) (names []string) {
				client := &collectingClient{}
				p := testProvider(t, client, sdk, tc.sampler)
				tracer := p.Tracer("server")
				for i := range 400 {
					var id oteltrace.TraceID
					binary.BigEndian.PutUint64(id[:], 1)
					binary.BigEndian.PutUint64(id[8:], uint64(i)*0x9E3779B97F4A7C15)
					parent := oteltrace.NewSpanContext(oteltrace.SpanContextConfig{TraceID: id, SpanID: oteltrace.SpanID{1}, TraceFlags: tc.parent(i), Remote: tc.remote})
					ctx, root := tracer.Start(oteltrace.ContextWithSpanContext(context.Background(), parent), fmt.Sprintf("root %d", i))
					_, child := tracer.Start(ctx, fmt.Sprintf("child %d", i))
					moduleCtx, module := root.TracerProvider().Tracer("module").Start(ctx, fmt.Sprintf("module %d", i))
					_, inModule := tracer.Start(moduleCtx, fmt.Sprintf("child of module %d", i))
					assert.Equal(t, root.SpanContext().IsSampled(), child.IsRecording())
					inModule.End()
					child.End()
					module.End()
					root.End()
				}
				require.NoError(t, p.Shutdown(t.Context()))
				for _, r := range client.requests {
					for _, scope := range r.ResourceSpans[0].ScopeSpans {
						for _, s := range scope.Spans {
							names = append(names, s.Name)
						}
					}
				}
				slices.Sort(names)
				return names
			}
			assert.Equal(t, sampled(true), sampled(false))
		})
	}
}

// blockedClient does not finish an upload before release is closed.
type blockedClient struct {
	collectingClient
	entered chan struct{}
	release chan struct{}
}

func (c *blockedClient) UploadTraces(ctx context.Context, spans []*tracepb.ResourceSpans) error {
	c.entered <- struct{}{}
	<-c.release
	return c.collectingClient.UploadTraces(ctx, spans)
}

func TestSpansAreDroppedAndNeverBlockARequestWhenTheCollectorIsTooSlow(t *testing.T) {
	client := &blockedClient{entered: make(chan struct{}, 100), release: make(chan struct{})}
	p := testProvider(t, client, false)
	tracer := p.Tracer("server")
	spans := func(n int) {
		for range n {
			_, s := tracer.Start(context.Background(), "span")
			s.End()
		}
	}
	spans(maxExportBatchSize)
	<-client.entered
	spans(maxQueuedSpans + 700)
	close(client.release)
	require.NoError(t, p.Shutdown(t.Context()))
	assert.Equal(t, maxExportBatchSize+maxQueuedSpans, client.spans())
}

type countingProcessor struct {
	started, ended []string
	flushed        int
}

func (p *countingProcessor) OnStart(_ context.Context, s sdktrace.ReadWriteSpan) {
	p.started = append(p.started, s.Name())
}
func (p *countingProcessor) OnEnd(s sdktrace.ReadOnlySpan)    { p.ended = append(p.ended, s.Name()) }
func (p *countingProcessor) Shutdown(context.Context) error   { return nil }
func (p *countingProcessor) ForceFlush(context.Context) error { p.flushed++; return nil }

func TestAProcessorThatAModuleRegistersGloballyGetsTheSpansOfTheRouter(t *testing.T) {
	client := &collectingClient{}
	p := testProvider(t, client, false)
	before := otel.GetTracerProvider()
	otel.SetTracerProvider(p.TracerProvider)
	defer otel.SetTracerProvider(before)
	tracer := p.Tracer("server")

	_, first := StartSpan(context.Background(), tracer, "before", oteltrace.SpanKindServer, nil)
	first.End()
	processor := &countingProcessor{}
	otel.GetTracerProvider().(*sdktrace.TracerProvider).RegisterSpanProcessor(processor)
	ctx, root := StartSpan(context.Background(), tracer, "root", oteltrace.SpanKindServer, nil)
	moduleCtx, module := otel.Tracer("module").Start(ctx, "module")
	_, inModule := StartSpan(moduleCtx, tracer, "in module", oteltrace.SpanKindInternal, nil)
	_, child := tracer.Start(ctx, "child")
	child.End()
	inModule.End()
	module.End()
	root.End()
	require.NoError(t, p.Shutdown(t.Context()))

	// It is not flushed, because a flush can take long.
	assert.Equal(t, &countingProcessor{started: []string{"root", "module", "in module", "child"}, ended: []string{"child", "in module", "module", "root"}}, processor)
	parents := map[string]string{}
	names := map[string]string{}
	for _, request := range client.requests {
		for _, scope := range request.ResourceSpans[0].ScopeSpans {
			for _, s := range scope.Spans {
				names[string(s.SpanId)] = s.Name
			}
		}
	}
	for _, request := range client.requests {
		for _, scope := range request.ResourceSpans[0].ScopeSpans {
			for _, s := range scope.Spans {
				parents[s.Name] = names[string(s.ParentSpanId)]
			}
		}
	}
	assert.Equal(t, map[string]string{"before": "", "root": "", "module": "root", "in module": "module", "child": "root"}, parents)
}

func TestAModuleReadsASpanWithTheTypesOfTheSDK(t *testing.T) {
	type view struct {
		Name       string
		Parent     oteltrace.SpanContext
		Kind       oteltrace.SpanKind
		Start      time.Time
		Status     sdktrace.Status
		Attributes []attribute.KeyValue
		Events     []sdktrace.Event
		Links      []sdktrace.Link
		Scope      instrumentation.Scope
		Resource   *resource.Resource
		Children   int
		Dropped    [3]int
		Ended      bool
	}
	read := func(sdk bool) view {
		p := testProvider(t, &collectingClient{}, sdk)
		remote := oteltrace.NewSpanContext(oteltrace.SpanContextConfig{TraceID: oteltrace.TraceID{1}, SpanID: oteltrace.SpanID{2}, TraceFlags: oteltrace.FlagsSampled, Remote: true})
		tracer := p.Tracer("server", oteltrace.WithInstrumentationVersion("1"))
		ctx, s := tracer.Start(oteltrace.ContextWithSpanContext(context.Background(), remote), "span", oteltrace.WithTimestamp(time.Unix(1, 0)),
			oteltrace.WithSpanKind(oteltrace.SpanKindServer), oteltrace.WithLinks(oteltrace.Link{SpanContext: remote}))
		s.SetAttributes(attribute.Int("a", 1), attribute.Int("b", 1), attribute.Int("a", 2))
		s.AddEvent("event", oteltrace.WithTimestamp(time.Unix(2, 0)))
		s.SetStatus(codes.Error, "failed")
		_, child := tracer.Start(ctx, "child")
		child.End()
		r := oteltrace.SpanFromContext(ctx).(sdktrace.ReadWriteSpan)
		return view{r.Name(), r.Parent(), r.SpanKind(), r.StartTime(), r.Status(), r.Attributes(), r.Events(), r.Links(), r.InstrumentationScope(), r.Resource(),
			r.ChildSpanCount(), [3]int{r.DroppedAttributes(), r.DroppedEvents(), r.DroppedLinks()}, !r.EndTime().IsZero()}
	}
	assert.Equal(t, read(true), read(false))
}

type discardClient struct{ collectingClient }

func (*discardClient) UploadTraces(context.Context, []*tracepb.ResourceSpans) error { return nil }

func BenchmarkSpan(b *testing.B) {
	common := []attribute.KeyValue{
		attribute.String("wg.router.version", "dev"), attribute.String("wg.router.cluster.name", ""), attribute.String("wg.router.config.version", "6e9dbed6-ec25-44f1-8693-4d44274fe9a6"),
		attribute.String("wg.client.name", "unknown"), attribute.String("wg.client.version", "missing"), attribute.String("wg.operation.protocol", "http"),
		attribute.String("wg.operation.name", "TestQuery"), attribute.String("wg.operation.type", "query"), attribute.String("wg.operation.hash", "1163600561566987607"),
	}
	for _, sdk := range []bool{true, false} {
		b.Run(map[bool]string{true: "sdk", false: "recorder"}[sdk], func(b *testing.B) {
			p := testProvider(b, &discardClient{}, sdk)
			tracer := p.Tracer("engine")
			ctx, root := tracer.Start(context.Background(), "root")
			defer root.End()
			b.ReportAllocs()
			for b.Loop() {
				_, s := StartSpan(ctx, tracer, "Engine - Fetch", oteltrace.SpanKindInternal, common)
				s.SetAttributes(attribute.String("wg.subgraph.name", "products"), attribute.String("wg.subgraph.id", "3"), attribute.Int("http.status_code", 200))
				s.End()
			}
		})
	}
}

func TestFlushAndShutdownExportWhatEndedBefore(t *testing.T) {
	client := &collectingClient{}
	p := testProvider(t, client, false)
	span := func() {
		_, s := p.Tracer("server").Start(context.Background(), "span")
		s.End()
	}
	span()
	require.NoError(t, p.ForceFlush(t.Context()))
	assert.Equal(t, 1, client.spans())
	span()
	require.NoError(t, p.Shutdown(t.Context()))
	assert.Equal(t, 2, client.spans())
	span()
	require.NoError(t, p.ForceFlush(t.Context()))
	assert.Equal(t, 2, client.spans())
}

func TestShutdownEndsAtItsDeadlineWhenTheCollectorHangs(t *testing.T) {
	client := &blockedClient{entered: make(chan struct{}, 100), release: make(chan struct{})}
	p := testProvider(t, client, false)
	_, s := p.Tracer("server").Start(context.Background(), "span")
	s.End()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	assert.ErrorIs(t, p.Shutdown(ctx), context.DeadlineExceeded)
	close(client.release)
}

func TestAProviderWithoutARecorderUsesTheSpansOfTheSDK(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	p := &Provider{TracerProvider: sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))}
	attributes := []attribute.KeyValue{attribute.String("a", "b")}
	_, s := StartSpan(t.Context(), p.Tracer("server"), "span", oteltrace.SpanKindClient, attributes)
	s.End()
	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, tracetest.SpanStub{
		Name: "span", SpanKind: oteltrace.SpanKindClient, Attributes: attributes, SpanContext: s.SpanContext(),
		StartTime: spans[0].StartTime, EndTime: spans[0].EndTime, Resource: spans[0].Resource,
		InstrumentationScope: instrumentation.Scope{Name: "server"}, InstrumentationLibrary: instrumentation.Scope{Name: "server"},
	}, spans[0])
}

// blockingProcessor fails the test if it is flushed.
type blockingProcessor struct {
	countingProcessor
	t  *testing.T
	mu sync.Mutex
}

func (p *blockingProcessor) OnStart(ctx context.Context, s sdktrace.ReadWriteSpan) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.countingProcessor.OnStart(ctx, s)
}
func (p *blockingProcessor) OnEnd(s sdktrace.ReadOnlySpan) {}
func (p *blockingProcessor) ForceFlush(context.Context) error {
	p.t.Error("the processor of a module was flushed")
	return nil
}

func TestAProcessorRegisteredDuringRequestsGetsAllLaterTracesAndNoSpanIsLost(t *testing.T) {
	client := &collectingClient{}
	p := testProvider(t, client, false)
	tracer := p.Tracer("server")
	processor := &blockingProcessor{t: t}
	trace := func() {
		ctx, root := StartSpan(context.Background(), tracer, "root", oteltrace.SpanKindServer, nil)
		_, child := StartSpan(ctx, tracer, "child", oteltrace.SpanKindInternal, nil)
		child.End()
		root.End()
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 50 {
				trace()
			}
		})
	}
	p.TracerProvider.RegisterSpanProcessor(processor)
	wg.Wait()
	processor.mu.Lock()
	processor.started = nil
	processor.mu.Unlock()
	trace()
	require.NoError(t, p.Shutdown(t.Context()))
	assert.Equal(t, []string{"root", "child"}, processor.started)
	assert.Equal(t, 2*201, client.spans())
}

func TestAParentOfAnotherProviderDoesNotDecideWithoutTheSampler(t *testing.T) {
	recording := testProvider(t, &collectingClient{}, false)
	client := &collectingClient{}
	never := testProvider(t, client, false, sdktrace.NeverSample())
	ctx, parent := StartSpan(context.Background(), recording.Tracer("server"), "parent", oteltrace.SpanKindServer, nil)
	childCtx, child := StartSpan(ctx, never.Tracer("server"), "child", oteltrace.SpanKindInternal, nil)
	child.End()
	parent.End()
	require.NoError(t, never.Shutdown(t.Context()))
	assert.False(t, oteltrace.SpanContextFromContext(childCtx).IsSampled())
	assert.Equal(t, 0, client.spans())
}

func TestABatchKeepsNoMemoryOfUnusualSpansAndScopes(t *testing.T) {
	b := &spanBatch{}
	b.add(instrumentation.Scope{Name: "router"}, make([]byte, 1000))
	b.reset()
	require.Len(t, b.scopes, 1)
	assert.Equal(t, []byte{}, b.scopes[0].spans)
	b.add(instrumentation.Scope{Name: "router"}, make([]byte, maxReusedBytes+1))
	b.reset()
	assert.Equal(t, &spanBatch{}, b)
	for i := range maxReusedScopes + 1 {
		b.add(instrumentation.Scope{Name: fmt.Sprint(i)}, make([]byte, 1))
	}
	b.reset()
	assert.Equal(t, &spanBatch{}, b)
}

// lifecycleProcessor counts what a check of the provider must not do to the exporters.
type lifecycleProcessor struct {
	countingProcessor
	flushes, shutdowns int
}

func (p *lifecycleProcessor) ForceFlush(context.Context) error { p.flushes++; return nil }
func (p *lifecycleProcessor) Shutdown(context.Context) error   { p.shutdowns++; return nil }

func TestTheCheckOfANewProviderLeavesItsProcessorsAsTheyAre(t *testing.T) {
	processor := &lifecycleProcessor{}
	sdk := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(routerProcessor{processor}))
	p := newProvider(sdk, &recorder{sampler: sdktrace.AlwaysSample()})
	require.NotNil(t, p.recorder)
	assert.Equal(t, &lifecycleProcessor{}, processor)
	assert.False(t, p.usesSDK())

	require.NoError(t, p.ForceFlush(t.Context()))
	require.NoError(t, p.Shutdown(t.Context()))
	assert.Equal(t, &lifecycleProcessor{flushes: 1, shutdowns: 1}, processor)
}

func TestTheSDKCreatesAllSpansIfASecondProcessorCannotBeFound(t *testing.T) {
	// The SDK calls the first processor directly here, as if it did not ask the context.
	sdk := sdktrace.NewTracerProvider()
	p := newProvider(sdk, &recorder{sampler: sdktrace.AlwaysSample()})
	require.Nil(t, p.recorder)
	processor := &countingProcessor{}
	sdk.RegisterSpanProcessor(processor)
	ctx, root := StartSpan(t.Context(), p.Tracer("server"), "root", oteltrace.SpanKindServer, nil)
	_, child := StartSpan(ctx, p.Tracer("server"), "child", oteltrace.SpanKindInternal, nil)
	child.End()
	root.End()
	assert.Equal(t, &countingProcessor{started: []string{"root", "child"}, ended: []string{"child", "root"}}, processor)
}

func TestAProviderThatSamplesNothingDoesNotNeedTheSDK(t *testing.T) {
	require.NotNil(t, NewUnsampledProvider().recorder)
}

func TestDroppedStartAttributesStayInTheOptionsOfTheCaller(t *testing.T) {
	attributes := []attribute.KeyValue{attribute.String("client.address", "127.0.0.1"), attribute.String("a", "1"), attribute.String("url.path", "/graphql"), attribute.String("b", "2")}
	want := slices.Clone(attributes)
	for _, sdk := range []bool{true, false} {
		p := testProvider(t, &collectingClient{}, sdk)
		_, s := (&FilteringTracerProvider{TracerProvider: p}).Tracer("server").Start(t.Context(), "span", oteltrace.WithAttributes(attributes...))
		assert.Equal(t, []attribute.KeyValue{attribute.String("a", "1"), attribute.String("b", "2")}, s.(*filteringSpan).Span.(sdktrace.ReadOnlySpan).Attributes())
		assert.Equal(t, want, attributes)
	}
}
