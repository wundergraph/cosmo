package trace

import (
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// attributesOf returns the attributes that spans have after the same random changes.
func attributesOf(t *testing.T, sdk bool, set func(a *SharedAttributes, s oteltrace.Span, attributes []attribute.KeyValue)) (before [][]attribute.KeyValue, exported []*tracepb.Span) {
	client := &collectingClient{}
	p := testProvider(t, client, sdk)
	tracer := (&FilteringTracerProvider{TracerProvider: p.TracerProvider}).Tracer("filtering")
	random := rand.New(rand.NewPCG(1, 2))
	values := []attribute.Value{
		attribute.StringValue("value"), attribute.StringValue(""), attribute.StringValue("a\xffb"), attribute.StringValue(strings.Repeat("ü", 4000)),
		attribute.IntValue(1), attribute.StringSliceValue([]string{"a"}), attribute.IntSliceValue([]int{1}), {},
	}
	keys := []attribute.Key{"http.request.method", "http.method", "server.address", "client.address", "network.peer.address", ""}
	list := func(name string, n, unusual int) []attribute.KeyValue {
		attributes := make([]attribute.KeyValue, n)
		for i := range attributes {
			attributes[i] = attribute.String("wg."+name+strconv.Itoa(random.IntN(1000)), strconv.Itoa(random.IntN(100)))
			if random.IntN(100) < unusual {
				attributes[i].Value = values[random.IntN(len(values))]
			}
			if random.IntN(100) < unusual {
				attributes[i].Key = keys[random.IntN(len(keys))]
			}
			if random.IntN(100) < unusual {
				attributes[i].Key = attribute.Key("wg.same" + strconv.Itoa(random.IntN(3)))
			}
		}
		return attributes
	}
	for request := range 400 {
		unusual := []int{0, 0, 3, 20}[request%4]
		size := []int{10, 60}[request/4%2]
		var all []attribute.KeyValue
		var shared SharedAttributes
		for range 5 {
			var tr oteltrace.Tracer = p.Tracer("router")
			if random.IntN(3) == 0 {
				tr = tracer
			}
			_, s := StartSpan(t.Context(), tr, "span", oteltrace.SpanKind(1+random.IntN(3)), list("start", random.IntN(3), unusual))
			for range random.IntN(6) {
				switch random.IntN(4) {
				case 0:
					s.SetAttributes(list("own", random.IntN(size), unusual)...)
				case 1:
					all = append(all, list("shared", random.IntN(size), unusual)...)
				case 2:
					set(&shared, s, all)
				case 3:
					if readable, ok := s.(interface{ Attributes() []attribute.KeyValue }); ok && random.IntN(4) == 0 {
						before = append(before, readable.Attributes())
					}
				}
			}
			s.End()
		}
	}
	require.NoError(t, p.Shutdown(t.Context()))
	for _, r := range client.requests {
		for _, scope := range r.ResourceSpans[0].ScopeSpans {
			for _, s := range scope.Spans {
				exported = append(exported, &tracepb.Span{Attributes: s.Attributes, DroppedAttributesCount: s.DroppedAttributesCount})
			}
		}
	}
	return before, exported
}

func TestSharedAttributesAreExportedLikeThoseThatEachSpanSets(t *testing.T) {
	copied := func(_ *SharedAttributes, s oteltrace.Span, attributes []attribute.KeyValue) {
		s.SetAttributes(append([]attribute.KeyValue(nil), attributes...)...)
	}
	used := 0
	shared := func(a *SharedAttributes, s oteltrace.Span, attributes []attribute.KeyValue) {
		a.SetOn(s, attributes)
		if s, ok := s.(*span); ok && s.data.shared.uses > 0 {
			used++
		}
	}
	for _, sdk := range []bool{false, true} {
		wantBefore, want := attributesOf(t, sdk, copied)
		gotBefore, got := attributesOf(t, sdk, shared)
		assert.Equal(t, wantBefore, gotBefore)
		require.Len(t, got, 2000)
		for i := range want {
			require.Equal(t, want[i].String(), got[i].String(), i)
		}
	}
	assert.NotZero(t, used)
}

// exportedLists returns the attributes of each exported span by its name.
func exportedLists(client *collectingClient) map[string][]string {
	lists := map[string][]string{}
	for _, r := range client.requests {
		for _, scope := range r.ResourceSpans[0].ScopeSpans {
			for _, s := range scope.Spans {
				list := []string{}
				for _, a := range s.Attributes {
					list = append(list, a.Key+"="+a.Value.GetStringValue())
				}
				lists[s.Name] = list
			}
		}
	}
	return lists
}

func TestAModuleThatChangesASharedAttributeOnOneSpanDoesNotChangeTheOtherSpans(t *testing.T) {
	client := &collectingClient{}
	p := testProvider(t, client, false)
	tracer := p.Tracer("router")
	attributes := []attribute.KeyValue{attribute.String("wg.client.name", "web"), attribute.String("wg.operation.name", "A")}
	var shared SharedAttributes
	for _, name := range []string{"first", "changed", "last"} {
		_, s := tracer.Start(t.Context(), name)
		shared.SetOn(s, attributes)
		if name == "changed" {
			s.SetAttributes(attribute.String("wg.client.name", "module"), attribute.String("own", "1"))
		}
		s.End()
	}
	require.NoError(t, p.Shutdown(t.Context()))
	assert.Equal(t, map[string][]string{
		"first":   {"wg.client.name=web", "wg.operation.name=A"},
		"changed": {"wg.client.name=module", "wg.operation.name=A", "own=1"},
		"last":    {"wg.client.name=web", "wg.operation.name=A"},
	}, exportedLists(client))
}

func TestRequestsAtTheSameTimeExportOnlyTheirOwnSharedAttributes(t *testing.T) {
	client := &collectingClient{}
	p := testProvider(t, client, false)
	tracer := p.Tracer("router")
	want := map[string][]string{}
	var requests, spans sync.WaitGroup
	for request := range 100 {
		id := strconv.Itoa(request)
		for step := range 5 {
			list := []string{}
			for i := range step + 1 {
				list = append(list, "wg.shared"+strconv.Itoa(i)+"="+id)
			}
			want[id+"/"+strconv.Itoa(step)] = append(list, "own="+id)
		}
		requests.Go(func() {
			var shared SharedAttributes
			var attributes []attribute.KeyValue
			for step := range 5 {
				// The list gets longer while the spans of the former steps are encoded.
				attributes = append(attributes, attribute.String("wg.shared"+strconv.Itoa(step), id))
				_, s := tracer.Start(t.Context(), id+"/"+strconv.Itoa(step))
				shared.SetOn(s, attributes)
				spans.Go(func() {
					s.SetAttributes(attribute.String("own", id))
					s.End()
				})
			}
		})
		if request%20 == 0 {
			// Former requests are exported while later ones use the memory of their spans again.
			spans.Go(func() { assert.NoError(t, p.ForceFlush(t.Context())) })
		}
	}
	requests.Wait()
	spans.Wait()
	require.NoError(t, p.Shutdown(t.Context()))
	assert.Equal(t, want, exportedLists(client))
}

func TestSettingSharedAttributesOnASpanThatIsNotRecordedAllocatesNothing(t *testing.T) {
	attributes := []attribute.KeyValue{attribute.String("wg.client.name", "web"), attribute.String("wg.operation.name", "A")}
	for _, sdk := range []bool{false, true} {
		p := testProvider(t, &collectingClient{}, sdk, sdktrace.NeverSample())
		for _, provider := range []oteltrace.TracerProvider{p.TracerProvider, &FilteringTracerProvider{TracerProvider: p.TracerProvider}} {
			_, s := provider.Tracer("router").Start(t.Context(), "span")
			var shared SharedAttributes
			assert.Equal(t, 0.0, testing.AllocsPerRun(100, func() { shared.SetOn(s, attributes) }))
		}
		require.NoError(t, p.Shutdown(t.Context()))
	}
}
