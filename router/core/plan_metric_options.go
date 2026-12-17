package core

import (
	"slices"
	"strings"

	"github.com/wundergraph/cosmo/router/pkg/metric"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

type planMetricOption struct {
	store  *metric.Metrics
	labels []attribute.KeyValue
	set    attribute.Set
	option otelmetric.MeasurementOption
}

// A normalized plan can serve operations with different names or literal values.
// Match the original operation and the full ordered labels before skipping NewSet.
// Order matters when custom attributes override a key.
func (rc *requestContext) planMetricOption(store metric.Store, labels []attribute.KeyValue) otelmetric.MeasurementOption {
	op := rc.operation
	ms, ok := store.(*metric.Metrics)
	if !ok || op == nil || !op.planCacheHit || op.preparedPlan == nil {
		return nil
	}
	plan := op.preparedPlan
	// The byte budget of the plan cache is charged once, when the plan is stored.
	// It can't account for labels that are added later.
	if plan.estimatedBytes != 0 {
		return nil
	}
	if op.hash != plan.operationHash || op.name != plan.operationName || op.opType != plan.operationType {
		return nil
	}

	// Keep the first few label sets. High-cardinality requests continue to
	// use the store cache without displacing an option another fetch is using.
	for i := range plan.metricOptions {
		slot := &plan.metricOptions[i]
		entry := slot.Load()
		if entry == nil {
			entry = plan.newMetricOption(ms, labels, i)
			if entry == nil {
				return nil
			}
			slot.CompareAndSwap(nil, entry)
			entry = slot.Load()
		}
		if entry.store != ms {
			return nil
		}
		if slices.Equal(entry.labels, labels) {
			return entry.option
		}
	}
	return nil
}

func (p *planWithMetaData) newMetricOption(store *metric.Metrics, labels []attribute.KeyValue, index int) *planMetricOption {
	if len(labels) > 10 {
		return nil
	}
	for _, kv := range labels {
		switch kv.Value.Type() {
		case attribute.STRING:
			if len(kv.Value.AsString()) > 256 {
				return nil
			}
		case attribute.BOOL, attribute.INT64:
		default:
			return nil
		}
		if len(kv.Key) > 256 {
			return nil
		}
	}

	// The input slice returns to a pool and strings can refer to request
	// buffers. Keep an owned copy in input order. NewSet sorts its argument.
	owned := slices.Clone(labels)
	for i, kv := range owned {
		owned[i].Key = attribute.Key(strings.Clone(string(kv.Key)))
		if kv.Value.Type() == attribute.STRING {
			owned[i].Value = attribute.StringValue(strings.Clone(kv.Value.AsString()))
		}
	}
	entry := &planMetricOption{
		store:  store,
		labels: owned,
		set:    attribute.NewSet(slices.Clone(owned)...),
	}
	// The transport and loader assemble successful fetch labels in different
	// orders. Share their option only if duplicate resolution agrees.
	for i := range index {
		previous := p.metricOptions[i].Load()
		if previous.set.Equals(&entry.set) {
			entry.option = previous.option
			return entry
		}
	}
	entry.option = store.BindRequestOption(entry.set)
	return entry
}
