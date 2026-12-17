package metric

import (
	"hash/maphash"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// Each graph caches merged labels. The shared provider owns the series.
type requestOptionCache struct {
	seed  maphash.Seed
	slots [64]atomic.Pointer[requestOption]
}

// Keep the variadic arguments with the merged option. Each array is full,
// so appending slice attributes always allocates separate storage.
type requestOption struct {
	otelmetric.MeasurementOption
	store  *Metrics
	attrs  attribute.Set
	add    [1]otelmetric.AddOption
	record [1]otelmetric.RecordOption
}

// RequestOption binds a set of request or fetch labels once for all its
// measurements. The embedded SDK option contains only the supplied labels,
// so passing it to a different store still applies that store's graph labels.
func RequestOption(store Store, attrs attribute.Set) otelmetric.MeasurementOption {
	if h, ok := store.(*Metrics); ok {
		return h.requestAttributes(attrs)
	}
	return otelmetric.WithAttributeSet(attrs)
}

func (h *Metrics) requestAttributes(attrs attribute.Set) *requestOption {
	cache := &h.requestCache
	index := maphash.Comparable(cache.seed, attrs.Equivalent()) % uint64(len(cache.slots))
	slot := &cache.slots[index]
	if entry := slot.Load(); entry != nil && entry.attrs.Equals(&attrs) {
		return entry
	}

	entry := h.newRequestOption(attrs)
	slot.Store(entry)
	return entry
}

// BindRequestOption builds a long-lived option from caller-owned labels.
// Bypass the graph cache, where equal strings may still refer to request buffers.
func (h *Metrics) BindRequestOption(attrs attribute.Set) otelmetric.MeasurementOption {
	return h.newRequestOption(attrs)
}

func (h *Metrics) newRequestOption(attrs attribute.Set) *requestOption {
	// Let the SDK resolve duplicate keys in the usual order. Publish a new
	// entry because an in-flight decrement can still hold the previous one.
	opt := otelmetric.WithAttributeSet(attrs)
	config := otelmetric.NewAddConfig([]otelmetric.AddOption{h.baseAttributesOpt, opt})
	merged := otelmetric.WithAttributeSet(config.Attributes())
	if h.meters.prom != nil || h.meters.otlp != nil {
		merged = &seriesOption{
			MeasurementOption: merged,
			prom:              h.meters.prom.prepare(config.Attributes()),
			otlp:              h.meters.otlp.prepare(config.Attributes()),
		}
	}
	return &requestOption{
		MeasurementOption: opt,
		store:             h,
		attrs:             attrs,
		add:               [1]otelmetric.AddOption{merged},
		record:            [1]otelmetric.RecordOption{merged},
	}
}

// NewAddConfig and NewRecordConfig ignore experimental options. Pass them
// through so the instrument can interpret them directly.
func (h *Metrics) requestAddOptions(opt otelmetric.AddOption) []otelmetric.AddOption {
	if entry, ok := opt.(*requestOption); ok && entry.store == h {
		return entry.add[:]
	}
	if _, experimental := opt.(interface{ Experimental() }); experimental {
		return []otelmetric.AddOption{h.baseAttributesOpt, opt}
	}
	attrs := otelmetric.NewAddConfig([]otelmetric.AddOption{opt}).Attributes()
	return h.requestAttributes(attrs).add[:]
}

func (h *Metrics) requestRecordOptions(opt otelmetric.RecordOption) []otelmetric.RecordOption {
	if entry, ok := opt.(*requestOption); ok && entry.store == h {
		return entry.record[:]
	}
	if _, experimental := opt.(interface{ Experimental() }); experimental {
		return []otelmetric.RecordOption{h.baseAttributesOpt, opt}
	}
	attrs := otelmetric.NewRecordConfig([]otelmetric.RecordOption{opt}).Attributes()
	return h.requestAttributes(attrs).record[:]
}
