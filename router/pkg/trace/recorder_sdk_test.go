package trace

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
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
	"google.golang.org/protobuf/proto"

	"github.com/wundergraph/cosmo/router/pkg/otel/otelconfig"
)

// These tests are about what modules and collectors see, which must be the same as with spans of the SDK.

func endSpans(p oteltrace.TracerProvider, n int) {
	tracer := p.Tracer("server")
	for range n {
		_, s := tracer.Start(context.Background(), "span")
		s.End()
	}
}

func TestAllSpansThatFitInTheQueueAreExportedAfterASlowUpload(t *testing.T) {
	client := &blockedClient{entered: make(chan struct{}, 100), release: make(chan struct{})}
	p := testProvider(t, client, false)
	endSpans(p, 512)
	<-client.entered
	endSpans(p, 2048)
	close(client.release)
	require.NoError(t, p.Shutdown(t.Context()))
	assert.Equal(t, 512+2048, client.spans())
}

func TestAFlushExportsWhatEndedBeforeWhileOtherRequestsEndSpans(t *testing.T) {
	for range 100 {
		client := &collectingClient{}
		p := testProvider(t, client, false)
		endSpans(p, 511)
		var wg sync.WaitGroup
		wg.Go(func() { endSpans(p, 2) })
		require.NoError(t, p.ForceFlush(t.Context()))
		flushed := client.spans()
		wg.Wait()
		require.NoError(t, p.Shutdown(t.Context()))
		require.GreaterOrEqual(t, flushed, 511)
		require.Equal(t, 513, client.spans())
	}
}

type stoppedClient struct {
	blockedClient
	stopped chan int
}

func (c *stoppedClient) Stop(context.Context) error {
	c.stopped <- c.spans()
	return nil
}

func TestTheLastSpansAreExportedBeforeTheClientStopsAfterTheDeadlineOfAShutdown(t *testing.T) {
	client := &stoppedClient{blockedClient: blockedClient{entered: make(chan struct{}, 100), release: make(chan struct{})}, stopped: make(chan int, 1)}
	p := testProvider(t, client, false)
	endSpans(p, 512)
	<-client.entered
	endSpans(p, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, p.Shutdown(ctx), context.DeadlineExceeded)
	close(client.release)
	select {
	case spans := <-client.stopped:
		assert.Equal(t, 513, spans)
	case <-time.After(10 * time.Second):
		t.Fatal("the client was not stopped")
	}
}

// collector is an OTLP endpoint.
func collector(t *testing.T) (url string, client *collectingClient) {
	t.Helper()
	client = &collectingClient{}
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body := io.Reader(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			body, _ = gzip.NewReader(r.Body)
		}
		b, err := io.ReadAll(body)
		request := &coltracepb.ExportTraceServiceRequest{}
		if err != nil || proto.Unmarshal(b, request) != nil {
			return
		}
		client.requests = append(client.requests, request)
	}))
	t.Cleanup(server.Close)
	return server.URL, client
}

func TestTheExportedResourceHasTheAttributesOfTheEnvironment(t *testing.T) {
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment.name=production,service.name=ignored,service.namespace=shop")
	t.Setenv("OTEL_SERVICE_NAME", "ignored too")
	defer otel.SetTracerProvider(otel.GetTracerProvider())
	url, client := collector(t)
	p, err := NewProvider(t.Context(), &ProviderConfig{Logger: zap.NewNop(), ServiceInstanceID: "id", Config: &Config{
		Enabled: true, Name: "router", Version: "1", Sampler: 1, Exporters: []*ExporterConfig{{Endpoint: url, Exporter: otelconfig.ExporterOTLPHTTP}},
	}})
	require.NoError(t, err)
	_, router := p.Tracer("server").Start(t.Context(), "router")
	router.End()
	_, module := otel.Tracer("module").Start(t.Context(), "module")
	want := module.(sdktrace.ReadOnlySpan).Resource()
	module.End()
	require.NoError(t, p.Shutdown(t.Context()))

	require.Contains(t, want.Attributes(), attribute.String("deployment.environment.name", "production"))
	require.Contains(t, want.Attributes(), attribute.String("service.name", "router"))
	for _, request := range client.requests {
		for _, r := range request.ResourceSpans {
			exported := map[string]string{}
			for _, a := range r.Resource.Attributes {
				exported[a.Key] = a.Value.GetStringValue()
			}
			expected := map[string]string{}
			for _, a := range want.Attributes() {
				expected[string(a.Key)] = ""
				if a.Value.Type() == attribute.STRING {
					expected[string(a.Key)] = a.Value.AsString()
				}
			}
			assert.Equal(t, expected, exported)
		}
	}
	assert.Equal(t, 2, client.spans())
}

func TestValuesThatOnlyTheSDKEncodesAreExportedTheSame(t *testing.T) {
	state, err := oteltrace.ParseTraceState("vendor=value")
	require.NoError(t, err)
	link := oteltrace.Link{SpanContext: oteltrace.NewSpanContext(oteltrace.SpanContextConfig{TraceID: oteltrace.TraceID{1}, SpanID: oteltrace.SpanID{2}, TraceState: state})}
	unusual := []attribute.KeyValue{
		attribute.Int64Slice("ints", []int64{1, 2}), attribute.BoolSlice("bools", []bool{true}), attribute.Float64Slice("floats", []float64{1.5}),
		attribute.ByteSlice("bytes", bytes.Repeat([]byte("b"), 4000)), attribute.Map("map", attribute.Int("a", 1), attribute.Int("a", 2)),
		attribute.Slice("slice", attribute.MapValue(attribute.Int("b", 1), attribute.Int("b", 2))), {Key: "empty"}, attribute.StringSlice("strings", []string{strings.Repeat("s", 4000)}),
	}
	at := func(n int64) time.Time { return time.Unix(n, 0) }
	export := func(sdk bool) map[string]string {
		client := &collectingClient{}
		p := testProvider(t, client, sdk)
		for name, scope := range map[string]oteltrace.Tracer{
			"usual scope": p.Tracer("usual"), "unusual scope": p.Tracer("unusual", oteltrace.WithInstrumentationAttributes(attribute.Int64Slice("ints", []int64{1}))),
			"module scope": p.TracerProvider.Tracer("module", oteltrace.WithInstrumentationAttributes(attribute.Int64Slice("ints", []int64{1}))),
			"":             p.Tracer(""),
		} {
			for i := range 2 {
				usual := []string{"first of ", "second of "}[i] + name
				_, s := scope.Start(context.Background(), usual, oteltrace.WithTimestamp(at(1)), oteltrace.WithLinks(link))
				s.End(oteltrace.WithTimestamp(at(2)))
			}
			_, s := scope.Start(context.Background(), "unusual values of "+name, oteltrace.WithTimestamp(at(1)), oteltrace.WithAttributes(unusual...))
			s.AddEvent("event", oteltrace.WithTimestamp(at(1)), oteltrace.WithAttributes(unusual...))
			l := link
			l.Attributes = unusual
			s.AddLink(l)
			s.End(oteltrace.WithTimestamp(at(2)))
		}
		require.NoError(t, p.Shutdown(t.Context()))
		spans := normalized(t, client.requests)
		for name, s := range spans {
			_, rest, _ := strings.Cut(s, `"spanId"`)
			head, _, _ := strings.Cut(s, `"traceId"`)
			spans[name] = head + rest
		}
		return spans
	}
	want := export(true)
	require.Len(t, want, 12)
	assert.Equal(t, want, export(false))
}

func TestUnsupportedAttributesOfTheResourceAreExported(t *testing.T) {
	client := &collectingClient{}
	exporter, err := newOTLPExporter(t.Context(), client)
	require.NoError(t, err)
	r := resource.NewSchemaless(attribute.Int64Slice("ints", []int64{1, 2}))
	batcher := newOTLPBatcher(exporter.(*otlpExporter), r, time.Hour, time.Minute, nil)
	p := newProvider(sdktrace.NewTracerProvider(sdktrace.WithResource(r), sdktrace.WithSpanProcessor(routerProcessor{batcher})),
		&recorder{resource: r, sampler: sdktrace.AlwaysSample(), limits: sdktrace.NewSpanLimits(), batchers: []*otlpBatcher{batcher}})
	endSpans(p, 1)
	require.NoError(t, p.Shutdown(t.Context()))
	require.Equal(t, 1, client.spans())
	values := client.requests[0].ResourceSpans[0].Resource.Attributes[0].Value.GetArrayValue().GetValues()
	require.Len(t, values, 2)
	assert.Equal(t, int64(2), values[1].GetIntValue())
}

// spanView is what a module can read from a span.
type spanView struct {
	Attributes []attribute.KeyValue
	Events     []sdktrace.Event
	Links      []sdktrace.Link
	Dropped    int
	Recording  bool
}

func viewOf(s sdktrace.ReadOnlySpan, dropped int) spanView {
	// The SDK renames keys in the slice that it returned before.
	return spanView{slices.Clone(s.Attributes()), s.Events(), s.Links(), dropped, s.EndTime().IsZero()}
}

func TestAReusedBufferHasNoValuesOfFormerRequests(t *testing.T) {
	p := testProvider(t, &collectingClient{}, false)
	_, started := StartSpan(t.Context(), p.Tracer("server"), "root", oteltrace.SpanKindServer, nil)
	s := started.(*span)
	for range 3 {
		s.SetAttributes(attribute.String("a", "value of a request"), attribute.String("b", "value of a request"))
	}
	buffer := s.data.attributes[:cap(s.data.attributes)]
	s.End()
	assert.Equal(t, make([]attribute.KeyValue, len(buffer)), buffer)
}

func TestAProcessorRegisteredDuringATraceGetsTheSpansThatStartLater(t *testing.T) {
	client := &collectingClient{}
	p := testProvider(t, client, false)
	ctx, root := StartSpan(t.Context(), p.Tracer("server"), "root", oteltrace.SpanKindServer, nil)
	processor := &countingProcessor{}
	p.TracerProvider.RegisterSpanProcessor(processor)
	_, child := StartSpan(ctx, p.Tracer("server"), "child", oteltrace.SpanKindInternal, nil)
	child.End()
	root.End()
	require.NoError(t, p.Shutdown(t.Context()))
	assert.Equal(t, &countingProcessor{started: []string{"child"}, ended: []string{"child"}}, processor)
	assert.Equal(t, 2, client.spans())
	assert.Equal(t, root.SpanContext().TraceID(), child.SpanContext().TraceID())
	assert.Equal(t, root.SpanContext(), child.(sdktrace.ReadOnlySpan).Parent())
}

func TestAModuleReadsTheSameBeforeAndAfterTheEndOfASpan(t *testing.T) {
	read := func(sdk bool) (views []spanView) {
		p := testProvider(t, &collectingClient{}, sdk)
		ctx, s := p.Tracer("server").Start(t.Context(), "span", oteltrace.WithTimestamp(time.Unix(1, 0)), oteltrace.WithSpanKind(oteltrace.SpanKindServer))
		s.SetAttributes(attribute.String("long", strings.Repeat("a", 4000)), attribute.String("", "invalid"), attribute.String("a", "1"), attribute.String("a", "2"),
			attribute.Bool("bool", true), attribute.Int64("int", -5), attribute.Float64("float", 1.5), attribute.StringSlice("list", []string{"a", ""}), attribute.StringSlice("empty list", nil), attribute.String("empty", ""),
			attribute.String("http.request.method", "POST"), attribute.String("network.peer.address", "10.0.0.1"))
		s.AddEvent("event", oteltrace.WithTimestamp(time.Unix(2, 0)), oteltrace.WithAttributes(attribute.String("b", "1")))
		s.AddLink(oteltrace.Link{SpanContext: oteltrace.NewSpanContext(oteltrace.SpanContextConfig{TraceID: oteltrace.TraceID{1}, SpanID: oteltrace.SpanID{2}}), Attributes: []attribute.KeyValue{attribute.String("c", "1")}})
		reader := oteltrace.SpanFromContext(ctx).(sdktrace.ReadWriteSpan)
		// The count is read before the attributes, because reading these must not change it.
		dropped := reader.DroppedAttributes()
		views = append(views, viewOf(reader, dropped))
		for i := range 200 {
			s.SetAttributes(attribute.Int(string(rune('A'+i)), i), attribute.Int("a", i))
		}
		dropped = reader.DroppedAttributes()
		views = append(views, viewOf(reader, dropped))
		s.End()
		views = append(views, viewOf(reader, reader.DroppedAttributes()))
		return views
	}
	want, got := read(true), read(false)
	for i, when := range []string{"before the limit", "at the limit", "after the end"} {
		assert.Equal(t, want[i], got[i], when)
	}
}

type startAttributes struct {
	countingProcessor
	attributes [][]attribute.KeyValue
}

func (p *startAttributes) OnStart(_ context.Context, s sdktrace.ReadWriteSpan) {
	p.attributes = append(p.attributes, s.Attributes())
}

func TestAProcessorOfAModuleSeesTheAttributesWhenASpanStarts(t *testing.T) {
	p := testProvider(t, &collectingClient{}, false)
	processor := &startAttributes{}
	p.TracerProvider.RegisterSpanProcessor(processor)
	attributes := []attribute.KeyValue{attribute.String("wg.client.name", "app")}
	_, s := StartSpan(t.Context(), p.Tracer("server"), "span", oteltrace.SpanKindInternal, attributes)
	s.End()
	assert.Equal(t, [][]attribute.KeyValue{attributes}, processor.attributes)
}

type readingExporter struct {
	span      oteltrace.Span
	recording []bool
}

func (e *readingExporter) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error {
	e.recording = append(e.recording, e.span.IsRecording())
	return nil
}
func (e *readingExporter) Shutdown(context.Context) error { return nil }

func TestAnExporterCanReadTheSpanThatEnds(t *testing.T) {
	exporter := &readingExporter{}
	p, err := NewProvider(t.Context(), &ProviderConfig{Logger: zap.NewNop(), MemoryExporter: exporter, Config: &Config{Enabled: true, Sampler: 1}})
	require.NoError(t, err)
	_, exporter.span = p.Tracer("server").Start(t.Context(), "span")
	done := make(chan struct{})
	go func() {
		exporter.span.End()
		close(done)
	}()
	select {
	case <-done:
		assert.Equal(t, []bool{false}, exporter.recording)
	case <-time.After(5 * time.Second):
		t.Fatal("the end of the span waits for itself")
	}
}

func TestNothingIsRecordedAfterTheShutdownOfAProvider(t *testing.T) {
	for name, shutdown := range map[string]func(p *Provider) error{
		"by the router": func(p *Provider) error { return p.Shutdown(context.Background()) },
		"by a module":   func(p *Provider) error { return p.TracerProvider.Shutdown(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			read := func(sdk bool) (sampled [2]bool) {
				p := testProvider(t, &collectingClient{}, sdk)
				early := p.Tracer("early")
				require.NoError(t, shutdown(p))
				for i, tracer := range []oteltrace.Tracer{early, p.Tracer("late")} {
					ctx, _ := tracer.Start(context.Background(), "span")
					sampled[i] = oteltrace.SpanContextFromContext(ctx).IsSampled()
				}
				return sampled
			}
			assert.Equal(t, read(true), read(false))
		})
	}
}

func TestALinkHasTheAttributesOfTheTimeWhenItWasAdded(t *testing.T) {
	_, s := testProvider(t, &collectingClient{}, false).Tracer("server").Start(t.Context(), "span")
	attributes := []attribute.KeyValue{attribute.String("id", "A")}
	s.AddLink(oteltrace.Link{Attributes: attributes})
	attributes[0] = attribute.String("id", "B")
	assert.Equal(t, []attribute.KeyValue{attribute.String("id", "A")}, s.(sdktrace.ReadOnlySpan).Links()[0].Attributes)
}

func TestLargeInputsNeedOnlyTheMemoryOfTheLimits(t *testing.T) {
	_, s := testProvider(t, &collectingClient{}, false).Tracer("server").Start(t.Context(), "span")
	many := make([]attribute.KeyValue, 100_000)
	for i := range many {
		many[i] = attribute.Int("same", i)
	}
	large := strings.Repeat("a", 50<<20)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	s.SetAttributes(many...)
	s.SetAttributes(attribute.String("large", large))
	s.End()
	runtime.ReadMemStats(&after)
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(1<<20))
}

func TestExportersStopIfAnotherOneCannotBeCreated(t *testing.T) {
	url, _ := collector(t)
	running := func() int {
		stacks := make([]byte, 4<<20)
		all := string(stacks[:runtime.Stack(stacks, true)])
		return strings.Count(all, "(*otlpBatcher).run") + strings.Count(all, "(*batchSpanProcessor).processQueue")
	}
	before := running()
	_, err := NewProvider(t.Context(), &ProviderConfig{Logger: zap.NewNop(), Config: &Config{
		Enabled: true, Sampler: 1, Exporters: []*ExporterConfig{{Endpoint: url, Exporter: otelconfig.ExporterOTLPHTTP}, {Endpoint: url, Exporter: "unknown"}},
	}})
	require.Error(t, err)
	// The exporters of an earlier test can still be counted in before and stop in the meantime.
	for range 100 {
		if running() <= before {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%d exporters still run, %d ran before", running(), before)
}

func TestStartSpanAcceptsWhatTheSDKAccepts(t *testing.T) {
	tracer := testProvider(t, &collectingClient{}, false).Tracer("server")
	_, s := StartSpan(t.Context(), tracer, "span", oteltrace.SpanKind(99), nil)
	assert.Equal(t, oteltrace.SpanKindInternal, s.(sdktrace.ReadOnlySpan).SpanKind())
	//lint:ignore SA1012 A module can do this.
	ctx, s := StartSpan(nil, tracer, "span", oteltrace.SpanKindServer, nil) //nolint:staticcheck
	assert.Equal(t, s, oteltrace.SpanFromContext(ctx))
}

// This code of an application must compile.
var (
	_ func(context.Context, *ProviderConfig) (*sdktrace.TracerProvider, error) = NewTracerProvider
	_                                                                          = func(o TracingHandlerOpts) { o.TracerProvider.RegisterSpanProcessor(nil) }
	_ *tracepb.Span
)

func TestANewRootCountsAsAChildLikeInTheSDK(t *testing.T) {
	children := func(sdk bool) int {
		tracer := testProvider(t, &collectingClient{}, sdk).Tracer("server")
		ctx, parent := tracer.Start(t.Context(), "parent")
		tracer.Start(ctx, "root", oteltrace.WithNewRoot())
		return parent.(sdktrace.ReadOnlySpan).ChildSpanCount()
	}
	assert.Equal(t, children(true), children(false))
}

func TestSpansWithoutTracingHaveTheSameContextAsThoseOfTheSDK(t *testing.T) {
	state, err := oteltrace.ParseTraceState("vendor=1")
	require.NoError(t, err)
	remote := oteltrace.NewSpanContext(oteltrace.SpanContextConfig{TraceID: oteltrace.TraceID{1}, SpanID: oteltrace.SpanID{2}, TraceFlags: oteltrace.FlagsSampled | oteltrace.FlagsRandom, TraceState: state, Remote: true})
	type view struct {
		traceID              oteltrace.TraceID
		flags                oteltrace.TraceFlags
		state                string
		remote, recording    bool
		newSpanID, inContext bool
	}
	views := func(p oteltrace.TracerProvider) []view {
		var views []view
		for _, options := range [][]oteltrace.SpanStartOption{nil, {oteltrace.WithNewRoot()}} {
			ctx := oteltrace.ContextWithSpanContext(t.Context(), remote)
			for range 2 {
				parent := oteltrace.SpanContextFromContext(ctx)
				child, s := p.Tracer("server").Start(ctx, "span", options...)
				c := s.SpanContext()
				v := view{traceID: c.TraceID(), flags: c.TraceFlags(), state: c.TraceState().String(), remote: c.IsRemote(), recording: s.IsRecording(),
					newSpanID: c.SpanID().IsValid() && c.SpanID() != parent.SpanID(), inContext: oteltrace.SpanContextFromContext(child).Equal(c)}
				if options != nil {
					// The ID is random.
					v.traceID = oteltrace.TraceID{}
				}
				views, ctx = append(views, v), child
			}
		}
		return views
	}
	assert.Equal(t, views(sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))), views(NewUnsampledProvider()))
}

// redactingProcessor changes the attributes in place, like the processors of the router.
type redactingProcessor struct{ countingProcessor }

func (*redactingProcessor) OnEnd(s sdktrace.ReadOnlySpan) {
	for i, a := range s.Attributes() {
		if a.Key == "secret" {
			s.Attributes()[i].Value = attribute.StringValue("redacted")
		}
	}
}

func TestAModuleCanRedactAttributesBeforeTheyAreExported(t *testing.T) {
	for _, late := range []bool{false, true} {
		exported := func(sdk bool) map[string]string {
			client := &collectingClient{}
			p := testProvider(t, client, sdk)
			if !late {
				p.TracerProvider.RegisterSpanProcessor(&redactingProcessor{})
			}
			ctx, root := StartSpan(t.Context(), p.Tracer("router"), "root", oteltrace.SpanKindServer, nil)
			if late {
				p.TracerProvider.RegisterSpanProcessor(&redactingProcessor{})
			}
			for name, tracer := range map[string]oteltrace.Tracer{"router": p.Tracer("router"), "module": p.TracerProvider.Tracer("module")} {
				_, s := StartSpan(ctx, tracer, name, oteltrace.SpanKindInternal, []attribute.KeyValue{attribute.String("secret", "password")})
				s.End()
			}
			root.End()
			require.NoError(t, p.Shutdown(t.Context()))
			secrets := map[string]string{}
			for _, r := range client.requests {
				for _, scope := range r.ResourceSpans[0].ScopeSpans {
					for _, s := range scope.Spans {
						secrets[s.Name] = ""
						for _, a := range s.Attributes {
							secrets[s.Name] += a.Value.GetStringValue()
						}
					}
				}
			}
			return secrets
		}
		want := map[string]string{"root": "", "router": "redacted", "module": "redacted"}
		assert.Equal(t, want, exported(true))
		assert.Equal(t, want, exported(false))
	}
}

func TestAnEventWithNestedValuesCountsItsDroppedAttributes(t *testing.T) {
	attributes := []attribute.KeyValue{attribute.Map("map", attribute.String("a", "b"))}
	for i := range 130 {
		attributes = append(attributes, attribute.Int(strconv.Itoa(i), i))
	}
	dropped := func(sdk bool) []int {
		_, s := testProvider(t, &collectingClient{}, sdk).Tracer("server").Start(t.Context(), "span")
		s.AddEvent("event", oteltrace.WithAttributes(attributes...))
		s.AddLink(oteltrace.Link{Attributes: attributes})
		s.End()
		r := s.(sdktrace.ReadOnlySpan)
		return []int{len(r.Events()[0].Attributes), r.Events()[0].DroppedAttributeCount, len(r.Links()[0].Attributes), r.Links()[0].DroppedAttributeCount}
	}
	assert.Equal(t, []int{128, 3, 128, 3}, dropped(true))
	assert.Equal(t, []int{128, 3, 128, 3}, dropped(false))
}

func TestAScopeThatOnlyTheSDKEncodesDoesNotCauseAnEmptyRequest(t *testing.T) {
	client := &collectingClient{}
	p := testProvider(t, client, false)
	_, s := p.Tracer("server", oteltrace.WithInstrumentationAttributes(attribute.Int64Slice("a", []int64{1}))).Start(t.Context(), "span")
	s.End()
	require.NoError(t, p.ForceFlush(t.Context()))
	assert.Equal(t, []int{1}, client.batches())
}

// slowClient needs some time for an upload, or until the deadline.
type slowClient struct {
	collectingClient
	delay atomic.Int64
}

func newSlowClient(delay time.Duration) *slowClient {
	c := &slowClient{}
	c.delay.Store(int64(delay))
	return c
}

func (c *slowClient) UploadTraces(ctx context.Context, spans []*tracepb.ResourceSpans) error {
	select {
	case <-time.After(time.Duration(c.delay.Load())):
		return c.collectingClient.UploadTraces(ctx, spans)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func testBatcher(t *testing.T, client otlptrace.Client, exportTimeout time.Duration) *otlpBatcher {
	t.Helper()
	exporter, err := newOTLPExporter(t.Context(), client)
	require.NoError(t, err)
	b := newOTLPBatcher(exporter.(*otlpExporter), resource.Empty(), time.Hour, exportTimeout, nil)
	t.Cleanup(func() { _ = b.Shutdown(context.Background()) })
	return b
}

func batchedSpans(b *otlpBatcher, n int, attributes ...attribute.KeyValue) {
	for range n {
		d := &spanData{name: "span", attributes: attributes, spanContext: oteltrace.NewSpanContext(oteltrace.SpanContextConfig{TraceID: oteltrace.TraceID{1}, SpanID: oteltrace.SpanID{1}, TraceFlags: oteltrace.FlagsSampled})}
		var e otlpEncoder
		e.batchedSpan(d)
		b.add(d, instrumentation.Scope{Name: "server"}, &e)
	}
}

func TestAFlushStopsItsUploadAtTheDeadlineAndKeepsTheOtherBatches(t *testing.T) {
	client := newSlowClient(time.Hour)
	b := testBatcher(t, client, time.Hour)
	batchedSpans(b, 100)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	require.Equal(t, context.DeadlineExceeded, b.ForceFlush(ctx))
	// The SDK also loses the batch of the upload that the deadline ends.
	batchedSpans(b, 7)
	client.delay.Store(0)
	ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, b.ForceFlush(ctx))
	assert.Equal(t, []int{7}, client.batches())
}

func TestAShutdownGivesEachBatchOfTheSDKItsOwnTimeout(t *testing.T) {
	client := newSlowClient(300 * time.Millisecond)
	b := testBatcher(t, client, 400*time.Millisecond)
	batchedSpans(b, 700, attribute.Int64Slice("a", []int64{1}))
	require.NoError(t, b.Shutdown(t.Context()))
	assert.Equal(t, []int{512, 188}, client.batches())
}

func TestANegativeTimeoutIsNoDeadlineForAnUpload(t *testing.T) {
	client := newSlowClient(time.Millisecond)
	b := testBatcher(t, client, -time.Second)
	batchedSpans(b, 1)
	require.NoError(t, b.ForceFlush(t.Context()))
	assert.Equal(t, []int{1}, client.batches())
}

func TestDiscardedAttributesAreNotKeptWhenTheSDKEncodesTheSpan(t *testing.T) {
	p := testProvider(t, &collectingClient{}, false)
	p.recorder.discardEndedAttributes = true
	_, s := p.Tracer("server").Start(t.Context(), "span")
	s.SetAttributes(attribute.Int64Slice("a", []int64{1}))
	s.End()
	assert.Empty(t, s.(sdktrace.ReadOnlySpan).Attributes())
}

type errorWithoutValue struct{ message string }

func (e *errorWithoutValue) Error() string { return e.message }

type panickingStringer struct{}

func (panickingStringer) String() string { panic("no text") }

func TestInvalidInputOfAModuleHasTheSameEffectAsInTheSDK(t *testing.T) {
	calls := map[string]func(oteltrace.Tracer, oteltrace.Span){
		"error that is a nil pointer": func(_ oteltrace.Tracer, s oteltrace.Span) { s.RecordError((*errorWithoutValue)(nil)) },
		"no error":                    func(_ oteltrace.Tracer, s oteltrace.Span) { s.RecordError(nil, nil) },
		"error with a nil option":     func(_ oteltrace.Tracer, s oteltrace.Span) { s.RecordError(io.EOF, nil) },
		"event with a nil option":     func(_ oteltrace.Tracer, s oteltrace.Span) { s.AddEvent("event", nil) },
		"event without a name":        func(_ oteltrace.Tracer, s oteltrace.Span) { s.AddEvent("", oteltrace.WithAttributes()) },
		"no attributes":               func(_ oteltrace.Tracer, s oteltrace.Span) { s.SetAttributes(); s.SetAttributes(nil...) },
		"attributes without a key or value": func(_ oteltrace.Tracer, s oteltrace.Span) {
			s.SetAttributes(attribute.KeyValue{}, attribute.KeyValue{Key: "a"}, attribute.String("", "b"), attribute.StringSlice("c", nil))
			s.AddEvent("event", oteltrace.WithAttributes(attribute.KeyValue{}, attribute.KeyValue{Key: "a"}))
			s.AddLink(oteltrace.Link{Attributes: []attribute.KeyValue{{}, {Key: "a"}}})
		},
		"empty link":     func(_ oteltrace.Tracer, s oteltrace.Span) { s.AddLink(oteltrace.Link{}) },
		"unknown status": func(_ oteltrace.Tracer, s oteltrace.Span) { s.SetStatus(codes.Code(99), "text") },
		"nil end option": func(_ oteltrace.Tracer, s oteltrace.Span) { s.End(nil) },
		"calls after the end": func(tracer oteltrace.Tracer, s oteltrace.Span) {
			s.End(oteltrace.WithTimestamp(time.Unix(5, 0)))
			s.End(nil)
			s.SetAttributes(attribute.String("a", "b"))
			s.SetName("late")
			s.SetStatus(codes.Error, "late")
			s.AddEvent("late")
			s.AddLink(oteltrace.Link{Attributes: []attribute.KeyValue{attribute.String("a", "b")}})
			s.RecordError((*errorWithoutValue)(nil), nil)
			_, child := tracer.Start(oteltrace.ContextWithSpan(context.Background(), s), "child")
			child.End()
		},
		"panic with a value without a text": func(_ oteltrace.Tracer, s oteltrace.Span) {
			defer s.End(oteltrace.WithStackTrace(false))
			panic(panickingStringer{})
		},
		"panic after the end": func(_ oteltrace.Tracer, s oteltrace.Span) {
			s.End()
			defer s.End()
			panic("late")
		},
		"nil start option": func(tracer oteltrace.Tracer, _ oteltrace.Span) { tracer.Start(context.Background(), "a", nil) },
		"nil context": func(tracer oteltrace.Tracer, _ oteltrace.Span) {
			_, s := tracer.Start(nil, "a") //nolint:staticcheck
			s.End()
		},
	}
	type exported struct {
		name       string
		attributes []attribute.KeyValue
		events     []sdktrace.Event
		links      []sdktrace.Link
		status     sdktrace.Status
		dropped    int
	}
	result := func(call func(oteltrace.Tracer, oteltrace.Span), sdk bool) (panicked string, spans []exported) {
		memory := tracetest.NewInMemoryExporter()
		p := testProvider(t, &collectingClient{}, sdk)
		if sdk {
			p.RegisterSpanProcessor(sdktrace.NewSimpleSpanProcessor(memory))
		} else {
			p.recorder.processors = append(p.recorder.processors, sdktrace.NewSimpleSpanProcessor(memory))
		}
		tracer := p.Tracer("module")
		_, s := tracer.Start(t.Context(), "span")
		func() {
			defer func() {
				if r := recover(); r != nil {
					panicked = fmt.Sprintf("%T %v", r, r)
				}
			}()
			call(tracer, s)
		}()
		// A panic with a lock of the SDK would block it.
		if panicked == "" {
			s.End()
		}
		for _, s := range memory.GetSpans() {
			for i := range s.Events {
				s.Events[i].Time = time.Time{}
			}
			spans = append(spans, exported{s.Name, s.Attributes, s.Events, s.Links, s.Status, s.DroppedAttributes})
		}
		return panicked, spans
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			wantPanic, want := result(call, true)
			gotPanic, got := result(call, false)
			assert.Equal(t, wantPanic, gotPanic)
			assert.Equal(t, want, got)
		})
	}
}

func TestAProviderWithoutTracingCreatesNoIDsAfterItsShutdown(t *testing.T) {
	p := NewUnsampledProvider()
	require.NoError(t, p.Shutdown(t.Context()))
	_, s := p.Tracer("server").Start(t.Context(), "span")
	assert.Equal(t, oteltrace.SpanContext{}, s.SpanContext())
}

func TestTheSDKCreatesTheSpansWithoutTracingWhenAModuleHasAProcessor(t *testing.T) {
	p := NewUnsampledProvider()
	tracer := p.Tracer("server")
	createdByRouter := func() bool {
		_, s := tracer.Start(t.Context(), "span")
		_, own := s.(unsampledSpan)
		return own
	}
	assert.True(t, createdByRouter())
	processor := &countingProcessor{}
	p.TracerProvider.RegisterSpanProcessor(processor)
	assert.False(t, createdByRouter())
	// Looking for it does not flush it.
	assert.Equal(t, &countingProcessor{}, processor)
}

func TestAShutdownWithoutTracingReturnsNoErrorAfterItsDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assert.NoError(t, NewUnsampledProvider().Shutdown(ctx))
}

func TestANegativeBatchTimeoutIsReplacedByTheDefault(t *testing.T) {
	url, _ := collector(t)
	p, err := NewProvider(t.Context(), &ProviderConfig{Logger: zap.NewNop(), MemoryExporter: nil, Config: &Config{
		Name: "router", Enabled: true, Sampler: 1, Exporters: []*ExporterConfig{{Endpoint: url, BatchTimeout: -time.Second}},
	}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = p.Shutdown(context.Background()) })
	assert.Equal(t, DefaultBatchTimeout, p.recorder.batchers[0].batchTimeout)
}

// errorOfSpan is an error with a text that depends on the span.
type errorOfSpan struct{ span sdktrace.ReadOnlySpan }

func (e errorOfSpan) Error() string { return "failed in " + e.span.Name() }

func TestTheTextOfARecordedErrorCanUseTheSpan(t *testing.T) {
	_, s := testProvider(t, &collectingClient{}, false).Tracer("server").Start(t.Context(), "request")
	recorded := make(chan struct{})
	go func() {
		s.RecordError(errorOfSpan{s.(sdktrace.ReadOnlySpan)})
		close(recorded)
	}()
	select {
	case <-recorded:
	case <-time.After(5 * time.Second):
		t.Fatal("the span waits for itself")
	}
	assert.Equal(t, []attribute.KeyValue{
		attribute.String("exception.type", "github.com/wundergraph/cosmo/router/pkg/trace.errorOfSpan"), attribute.String("exception.message", "failed in request"),
	}, s.(sdktrace.ReadOnlySpan).Events()[0].Attributes)
}

// hangingClient does not finish an upload before its context ends.
type hangingClient struct {
	collectingClient
	entered chan struct{}
}

func (c *hangingClient) UploadTraces(ctx context.Context, _ []*tracepb.ResourceSpans) error {
	c.entered <- struct{}{}
	<-ctx.Done()
	return ctx.Err()
}

func TestCancelledFlushesDoNotGrowTheQueue(t *testing.T) {
	client := &hangingClient{entered: make(chan struct{})}
	// Without run nothing else exports the spans.
	b := &otlpBatcher{client: client, full: make(chan struct{}, 1)}
	batchedSpans(b, maxQueuedSpans)
	for range 5 {
		ctx, cancel := context.WithCancel(t.Context())
		flushed := make(chan error)
		go func() { flushed <- b.exportQueue(ctx) }()
		<-client.entered
		// Only the place of the batch in the upload is free.
		batchedSpans(b, maxQueuedSpans)
		cancel()
		require.EqualError(t, <-flushed, "traces export: context canceled")
		spans := 0
		for _, batch := range b.queue {
			spans += batch.count
		}
		assert.Equal(t, []int{maxQueuedSpans, maxQueuedSpans}, []int{spans, b.queued})
	}
}

func TestAnEventDoesNotKeepItsDroppedAttributes(t *testing.T) {
	_, s := testProvider(t, &collectingClient{}, false).Tracer("server").Start(t.Context(), "span")
	attributes := make([]attribute.KeyValue, 200)
	for i := range attributes {
		attributes[i] = attribute.Int(strconv.Itoa(i), i)
	}
	s.AddEvent("event", oteltrace.WithAttributes(attributes...))
	event := s.(*span).data.optional.events[0]
	assert.Equal(t, attributes[:128], event.Attributes)
	// Nothing is behind them in the same memory.
	assert.Equal(t, make([]attribute.KeyValue, cap(event.Attributes)-128), event.Attributes[128:cap(event.Attributes)])
}

func TestABatchWithALargeScopeIsNotReused(t *testing.T) {
	batch := &spanBatch{}
	require.True(t, batch.add(instrumentation.Scope{SchemaURL: strings.Repeat("a", maxReusedBytes)}, []byte("span")))
	batch.reset()
	assert.Empty(t, batch.scopes)
}

// failingClient counts its uploads, which all fail.
type failingClient struct {
	collectingClient
	err error
}

func (c *failingClient) UploadTraces(context.Context, []*tracepb.ResourceSpans) error { return c.err }

func TestEveryFailedUploadOfAShutdownIsReported(t *testing.T) {
	client := &failingClient{err: errors.New("no collector")}
	var reported []string
	handler := otel.GetErrorHandler()
	defer otel.SetErrorHandler(handler)
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { reported = append(reported, err.Error()) }))
	b := &otlpBatcher{client: client, batchTimeout: time.Hour, other: routerProcessor{}, full: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	batchedSpans(b, 700)
	// The shutdown starts before the export of the full batch.
	<-b.full
	close(b.stop)
	b.run()
	assert.Equal(t, []string{"traces export: no collector", "traces export: no collector"}, reported)
}

func TestTheClientOfTheRouterSendsAllFormsOfABatch(t *testing.T) {
	for _, name := range otlpHTTPClientVariables {
		t.Setenv(name, "")
	}
	url, received := collector(t)
	exporter, err := createExporter(zap.NewNop(), &ExporterConfig{Exporter: otelconfig.ExporterOTLPHTTP, Endpoint: url})
	require.NoError(t, err)
	require.IsType(t, encodedClient{}, exporter.(*otlpExporter).client)
	r := resource.NewWithAttributes("https://example.com/resource", attribute.String("service.name", "router"))
	b := newOTLPBatcher(exporter.(*otlpExporter), r, time.Hour, time.Minute, nil)
	add := func(scope, name string, value attribute.Value) {
		d := &spanData{name: name, spanContext: oteltrace.NewSpanContext(oteltrace.SpanContextConfig{TraceID: oteltrace.TraceID{1}, SpanID: oteltrace.SpanID{1}, TraceFlags: oteltrace.FlagsSampled}), attributes: []attribute.KeyValue{{Key: "key", Value: value}}}
		var e otlpEncoder
		e.batchedSpan(d)
		b.add(d, instrumentation.Scope{Name: scope}, &e)
	}
	exported := func() map[string][]string {
		require.NoError(t, b.ForceFlush(t.Context()))
		spans := map[string][]string{}
		for _, request := range received.requests {
			for _, resourceSpans := range request.ResourceSpans {
				assert.Equal(t, "router", resourceSpans.Resource.Attributes[0].Value.GetStringValue())
				assert.Equal(t, "https://example.com/resource", resourceSpans.SchemaUrl)
				for _, scope := range resourceSpans.ScopeSpans {
					for _, s := range scope.Spans {
						spans[scope.Scope.Name] = append(spans[scope.Scope.Name], s.Name)
					}
				}
			}
		}
		received.requests = nil
		return spans
	}
	add("server", "one", attribute.StringValue("a"))
	assert.Equal(t, map[string][]string{"server": {"one"}}, exported())
	add("server", "one", attribute.StringValue("a"))
	add("engine", "two", attribute.StringValue("a"))
	add("server", "three", attribute.StringValue("a"))
	assert.Equal(t, map[string][]string{"server": {"one", "three"}, "engine": {"two"}}, exported())
	add("server", "encoded", attribute.StringValue("a"))
	add("server", "of the SDK", attribute.Int64SliceValue([]int64{1}))
	assert.Equal(t, map[string][]string{"server": {"encoded", "of the SDK"}}, exported())
	add("server", "larger than what is reused", attribute.StringValue(strings.Repeat("a", 2*maxReusedExport)))
	assert.Equal(t, map[string][]string{"server": {"larger than what is reused"}}, exported())
	add("server", "after it", attribute.StringValue("a"))
	assert.Equal(t, map[string][]string{"server": {"after it"}}, exported())
	require.NoError(t, b.Shutdown(t.Context()))
}

func TestFullBatchesThatWaitAreExportedTogether(t *testing.T) {
	client := &collectingClient{}
	exported := func(b *otlpBatcher) []int {
		client.requests = nil
		for batches := b.take(maxExportBatchSize); len(batches) > 0; batches = b.take(maxExportBatchSize) {
			require.NoError(t, b.export(t.Context(), batches...))
		}
		return client.batches()
	}
	// Without run nothing else exports the spans.
	b := &otlpBatcher{client: client, full: make(chan struct{}, 1)}
	batchedSpans(b, 3*maxExportBatchSize+10)
	assert.Equal(t, []int{3 * maxExportBatchSize}, exported(b))
	assert.Equal(t, 10, b.queued)

	// Each of these batches has 0.4 MB, and a request can have 1 MB.
	b = &otlpBatcher{client: client, full: make(chan struct{}, 1)}
	batchedSpans(b, 5*maxExportBatchSize, attribute.String("key", strings.Repeat("a", 750)))
	assert.Equal(t, []int{2 * maxExportBatchSize, 2 * maxExportBatchSize, maxExportBatchSize}, exported(b))

	// A batch is never too large for a request of its own.
	b = &otlpBatcher{client: client, full: make(chan struct{}, 1)}
	batchedSpans(b, 2*maxExportBatchSize, attribute.String("key", strings.Repeat("a", 3000)))
	assert.Equal(t, []int{maxExportBatchSize, maxExportBatchSize}, exported(b))
}

func TestBatchesInOneRequestHaveEachScopeOnce(t *testing.T) {
	client := &collectingClient{}
	b := &otlpBatcher{client: client}
	batch := func(scopes ...string) *spanBatch {
		batch := &spanBatch{}
		for i, scope := range scopes {
			var e otlpEncoder
			e.batchedSpan(&spanData{name: scope + strconv.Itoa(i)})
			require.True(t, batch.add(instrumentation.Scope{Name: scope}, e.b))
		}
		return batch
	}
	reused := batch("unused", "engine")
	reused.reset()
	require.NoError(t, b.export(t.Context(), batch("server", "engine", "server"), reused, batch("other", "engine", "server")))
	got := map[string][]string{}
	require.Len(t, client.requests[0].ResourceSpans[0].ScopeSpans, 3)
	for _, scope := range client.requests[0].ResourceSpans[0].ScopeSpans {
		for _, s := range scope.Spans {
			got[scope.Scope.Name] = append(got[scope.Scope.Name], s.Name)
		}
	}
	assert.Equal(t, map[string][]string{"server": {"server0", "server2", "server2"}, "engine": {"engine1", "engine1"}, "other": {"other0"}}, got)
}

func TestLargeSpansDoNotFillTheLongerQueue(t *testing.T) {
	queued := func(valueSize int) (spans, bytes int) {
		b := &otlpBatcher{client: &collectingClient{}, full: make(chan struct{}, 1)}
		batchedSpans(b, 2*maxQueuedSpans, attribute.String("key", strings.Repeat("a", valueSize)))
		spans, bytes = b.queued, b.queuedBytes
		require.NoError(t, b.exportQueue(t.Context()))
		assert.Equal(t, []int{0, 0}, []int{b.queued, b.queuedBytes})
		return spans, bytes
	}
	spans, _ := queued(10)
	assert.Equal(t, maxQueuedSpans, spans)
	// Each span has 1061 bytes.
	spans, bytes := queued(1000)
	assert.Equal(t, []int{maxQueuedBytes / 1061, maxQueuedBytes / 1061 * 1061}, []int{spans, bytes})
	// The SDK would keep these too.
	spans, _ = queued(5000)
	assert.Equal(t, maxQueuedSDKSpans, spans)
}

func TestASpanThatStartedBeforeTheRequestWaitedIsExportedWithItsFullDuration(t *testing.T) {
	type times struct{ start, end time.Duration }
	export := func(sdk bool) (got map[string]times) {
		synctest.Test(t, func(t *testing.T) {
			client := &collectingClient{}
			p := testProvider(t, client, sdk)
			arrival := time.Now()
			handler := NewTracingHandler(TracingHandlerOpts{TraceConfig: &Config{Enabled: true}, Provider: p,
				HealthCheckPath: "/health", ReadinessCheckPath: "/health/ready", LivenessCheckPath: "/health/live",
				SpanNameFormatter: func(string, *http.Request) string { return "root" }})(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				tracer := p.Tracer("engine")
				_, child := tracer.Start(r.Context(), "child")
				time.Sleep(20 * time.Millisecond)
				child.End()
				_, explicit := tracer.Start(r.Context(), "explicit", oteltrace.WithTimestamp(arrival.Add(time.Millisecond)))
				explicit.End(oteltrace.WithTimestamp(arrival.Add(2 * time.Millisecond)))
				// A time without a monotonic clock, as after a conversion.
				_, wall := tracer.Start(r.Context(), "wall clock", oteltrace.WithTimestamp(arrival.Round(0)))
				wall.End()
				time.Sleep(10 * time.Millisecond)
			}))
			time.Sleep(300 * time.Millisecond)
			r := httptest.NewRequest(http.MethodPost, "/graphql", nil)
			handler.ServeHTTP(httptest.NewRecorder(), r.WithContext(otelhttp.ContextWithStartTime(r.Context(), arrival)))
			require.NoError(t, p.Shutdown(t.Context()))

			got = map[string]times{}
			for _, request := range client.requests {
				for _, resource := range request.ResourceSpans {
					for _, scope := range resource.ScopeSpans {
						for _, s := range scope.Spans {
							since := func(ns uint64) time.Duration { return time.Unix(0, int64(ns)).Sub(arrival) }
							got[s.Name] = times{since(s.StartTimeUnixNano), since(s.EndTimeUnixNano)}
						}
					}
				}
			}
		})
		return got
	}
	want := map[string]times{
		"root":       {0, 330 * time.Millisecond},
		"child":      {300 * time.Millisecond, 320 * time.Millisecond},
		"explicit":   {time.Millisecond, 2 * time.Millisecond},
		"wall clock": {0, 320 * time.Millisecond},
	}
	got := export(false)
	assert.Equal(t, export(true), got)
	assert.Equal(t, want, got)
}
