package metric

import (
	"hash/maphash"
	"math"
	"slices"
	"strings"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// requestOptionCache has the prepared options of recent label lists. The shared
// meter provider still enforces cardinality independently for each instrument
// across reloads.
type requestOptionCache struct {
	seed  maphash.Seed
	slots [1024]atomic.Pointer[requestOption]
}

// requestOption has the options for one list of labels. It is also the option with these labels alone,
// for a store that does not know it.
type requestOption struct {
	otelmetric.MeasurementOption
	store *Metrics
	hash  uint64
	attrs []attribute.KeyValue
	// add and record have one mergedOption.
	add    []otelmetric.AddOption
	record []otelmetric.RecordOption
}

// mergedOption also has the base attributes.
type mergedOption struct {
	otelmetric.MeasurementOption
	promAdd    []otelmetric.AddOption
	promRecord []otelmetric.RecordOption
}

// noAttributes is for a store that measures nothing, so nobody reads the labels.
var noAttributes = otelmetric.WithAttributeSet(*attribute.EmptySet())

// AttributesOption returns the option for the labels of a measurement. It does not keep attrs, but can
// sort them. It is faster than a new attribute.Set if the store has measured the same labels before.
func AttributesOption(store Store, attrs []attribute.KeyValue) otelmetric.MeasurementOption {
	h, ok := store.(*Metrics)
	if !ok {
		if _, ok := store.(*NoopMetrics); ok {
			return noAttributes
		}
		return otelmetric.WithAttributeSet(attribute.NewSet(attrs...))
	}
	hash, ok := hashAttributes(h.requestCache.seed, attrs)
	if !ok {
		return otelmetric.WithAttributeSet(attribute.NewSet(attrs...))
	}
	if h.series != nil {
		if s := h.series.get(hash, attrs); s != nil {
			return s
		}
	}
	// Labels with the same slot must not replace each other for every request.
	var free *atomic.Pointer[requestOption]
	for i := range uint64(4) {
		slot := &h.requestCache.slots[(hash+i)%uint64(len(h.requestCache.slots))]
		o := slot.Load()
		if o == nil {
			free = slot
			break
		}
		if o.hash == hash && equalAttributes(o.attrs, attrs) {
			return o
		}
		if i == hash>>62 {
			free = slot
		}
	}
	// Publish a new entry because an in-flight decrement can still hold the previous one.
	o := h.newRequestOption(hash, attrs)
	free.Store(o)
	return o
}

func (h *Metrics) newRequestOption(hash uint64, attrs []attribute.KeyValue) *requestOption {
	attrs = slices.Clone(attrs)
	for i, attr := range attrs {
		if attr.Value.Type() == attribute.STRING {
			// A label can be a small part of a large request, which must not stay in memory.
			attrs[i].Value = attribute.StringValue(strings.Clone(attr.Value.AsString()))
		}
	}
	labels := otelmetric.WithAttributeSet(attribute.NewSet(slices.Clone(attrs)...)) // NewSet sorts its input.
	// Let the SDK resolve duplicate keys in the usual order.
	config := otelmetric.NewAddConfig([]otelmetric.AddOption{h.baseAttributesOpt, labels})
	prom := otelmetric.WithAttributeSet(withoutExcludedLabels(config.Attributes()))
	merged := &mergedOption{
		MeasurementOption: otelmetric.WithAttributeSet(config.Attributes()),
		promAdd:           []otelmetric.AddOption{prom},
		promRecord:        []otelmetric.RecordOption{prom},
	}
	return &requestOption{
		MeasurementOption: labels, store: h, hash: hash, attrs: attrs,
		add: []otelmetric.AddOption{merged}, record: []otelmetric.RecordOption{merged},
	}
}

func (h *Metrics) requestAddOptions(opt otelmetric.AddOption) []otelmetric.AddOption {
	if s, ok := opt.(*requestSeries); ok {
		opt = s.requestOption
	}
	if o, ok := opt.(*requestOption); ok && o.store == h {
		// The callers append to it.
		return slices.Clip(o.add)
	}
	return []otelmetric.AddOption{h.baseAttributesOpt, opt}
}

func (h *Metrics) requestRecordOptions(opt otelmetric.RecordOption) []otelmetric.RecordOption {
	if s, ok := opt.(*requestSeries); ok {
		opt = s.requestOption
	}
	if o, ok := opt.(*requestOption); ok && o.store == h {
		return slices.Clip(o.record)
	}
	return []otelmetric.RecordOption{h.baseAttributesOpt, opt}
}

// hashAttributes returns false for labels with lists.
func hashAttributes(seed maphash.Seed, attrs []attribute.KeyValue) (uint64, bool) {
	const prime = 0x9E3779B97F4A7C15
	h := uint64(len(attrs))
	for i := range attrs {
		v := &attrs[i].Value
		switch v.Type() {
		case attribute.STRING:
			h ^= maphash.String(seed, v.AsString())
		case attribute.INT64:
			h ^= uint64(v.AsInt64())
		case attribute.BOOL:
			if v.AsBool() {
				h ^= 1
			}
		case attribute.FLOAT64:
			h ^= math.Float64bits(v.AsFloat64())
		default:
			return 0, false
		}
		h = (h ^ h>>29) * prime
	}
	return h ^ h>>32, true
}

func equalAttributes(a, b []attribute.KeyValue) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := &a[i], &b[i]
		if x.Key != y.Key || x.Value.Type() != y.Value.Type() {
			return false
		}
		switch x.Value.Type() {
		case attribute.STRING:
			if x.Value.AsString() != y.Value.AsString() {
				return false
			}
		case attribute.FLOAT64:
			if math.Float64bits(x.Value.AsFloat64()) != math.Float64bits(y.Value.AsFloat64()) {
				return false
			}
		case attribute.BOOL:
			if x.Value.AsBool() != y.Value.AsBool() {
				return false
			}
		default:
			if x.Value.AsInt64() != y.Value.AsInt64() {
				return false
			}
		}
	}
	return true
}
