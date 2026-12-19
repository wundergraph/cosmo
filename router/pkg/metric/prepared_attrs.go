package metric

import (
	"hash/maphash"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// Each graph store has fixed base attributes. Only the merged labels are
// cached here. The shared meter provider still filters labels and enforces
// cardinality independently for each instrument across reloads.
type requestOptionCache struct {
	seed  maphash.Seed
	slots [64]atomic.Pointer[requestOption]
}

type requestOption struct {
	attrs  attribute.Set
	merged otelmetric.MeasurementOption
}

func (h *Metrics) requestAttributes(attrs attribute.Set) otelmetric.MeasurementOption {
	cache := &h.requestCache
	index := maphash.Comparable(cache.seed, attrs.Equivalent()) % uint64(len(cache.slots))
	slot := &cache.slots[index]
	if entry := slot.Load(); entry != nil && entry.attrs.Equals(&attrs) {
		return entry.merged
	}

	// Let the SDK resolve duplicate keys in the usual order. Publish a new
	// entry because an in-flight decrement can still hold the previous one.
	config := otelmetric.NewAddConfig([]otelmetric.AddOption{h.baseAttributesOpt, otelmetric.WithAttributeSet(attrs)})
	merged := otelmetric.WithAttributeSet(config.Attributes())
	slot.Store(&requestOption{attrs: attrs, merged: merged})
	return merged
}

// NewAddConfig and NewRecordConfig ignore experimental options. Pass them
// through so the instrument can interpret them directly.
func (h *Metrics) requestAddOptions(opt otelmetric.AddOption) []otelmetric.AddOption {
	if _, experimental := opt.(interface{ Experimental() }); experimental {
		return []otelmetric.AddOption{h.baseAttributesOpt, opt}
	}
	attrs := otelmetric.NewAddConfig([]otelmetric.AddOption{opt}).Attributes()
	return []otelmetric.AddOption{h.requestAttributes(attrs)}
}

func (h *Metrics) requestRecordOptions(opt otelmetric.RecordOption) []otelmetric.RecordOption {
	if _, experimental := opt.(interface{ Experimental() }); experimental {
		return []otelmetric.RecordOption{h.baseAttributesOpt, opt}
	}
	attrs := otelmetric.NewRecordConfig([]otelmetric.RecordOption{opt}).Attributes()
	return []otelmetric.RecordOption{h.requestAttributes(attrs)}
}
