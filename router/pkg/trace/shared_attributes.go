package trace

import (
	"slices"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// SharedAttributes has the attributes that many spans of a request have, so that they are encoded once.
// The zero value is ready to use.
type SharedAttributes struct {
	mu       sync.Mutex
	recorder *recorder
	// unusable is set if each span needs its own copy.
	unusable   bool
	attributes []attribute.KeyValue
	// exported are the attributes after the transformers, or nil if these changed none.
	exported []attribute.KeyValue
	encoded  []byte
	// ends are the positions in encoded after each attribute.
	ends []int32
	// keys has the bits of all keys.
	keys uint64
}

// SetOn does the same as span.SetAttributes with the attributes. Every call must have the same list,
// to which attributes can be added in between.
func (a *SharedAttributes) SetOn(s oteltrace.Span, attributes []attribute.KeyValue) {
	if len(attributes) == 0 {
		return
	}
	recorded := s
	if f, ok := s.(*filteringSpan); ok {
		recorded = f.Span
	}
	if s, ok := recorded.(*span); ok && a.encode(s.tracer.recorder, attributes) {
		s.setShared(a, attributes)
		return
	}
	// Most spans of a router that samples few requests record nothing, so they need no copy.
	if s.IsRecording() {
		s.SetAttributes(slices.Clone(attributes)...)
	}
}

// encode returns false if spans of the recorder can't use the encoded attributes.
func (a *SharedAttributes) encode(r *recorder, attributes []attribute.KeyValue) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.recorder == nil {
		a.recorder = r
	}
	if a.unusable || a.recorder != r {
		return false
	}
	from := len(a.attributes)
	if len(attributes) <= from {
		return true
	}
	if a.encoded == nil {
		a.encoded, a.ends = make([]byte, 0, 48*cap(attributes)), make([]int32, 0, cap(attributes))
	}
	e := otlpEncoder{b: a.encoded}
	for i := from; i < len(attributes); i++ {
		v := attributes[i]
		if v.Value.Type() != attribute.STRING || len(v.Value.AsString()) > r.limits.AttributeValueLengthLimit || !v.Valid() || !sameKeyInAllSpans(v.Key) ||
			a.keys&keyBit(v.Key) != 0 && hasKey(attributes[:i], v.Key) {
			a.unusable = true
			return false
		}
		a.keys |= keyBit(v.Key)
		r.transformValue(&v)
		if a.exported == nil && v.Value != attributes[i].Value {
			a.exported = slices.Clone(attributes[:i])
		}
		if a.exported != nil {
			a.exported = append(a.exported, v)
		}
		e.attributes(9, []attribute.KeyValue{v})
		a.ends = append(a.ends, int32(len(e.b)))
	}
	if e.unsupported {
		a.unusable = true
		return false
	}
	a.attributes, a.encoded = attributes, e.b
	return true
}

func hasKey(attributes []attribute.KeyValue, key attribute.Key) bool {
	return slices.ContainsFunc(attributes, func(a attribute.KeyValue) bool { return a.Key == key })
}

// sameKeyInAllSpans returns false if the kind of the span or its tracer decides about the key.
func sameKeyInAllSpans(key attribute.Key) bool {
	if strings.HasPrefix(string(key), "wg.") {
		return true
	}
	_, dropped := semconvDropKeys[key]
	return !dropped && oldSemconvKey(key, oteltrace.SpanKindClient) == key && oldSemconvKey(key, oteltrace.SpanKindServer) == key
}

// sharedOfSpan are the shared attributes that a span has.
type sharedOfSpan struct {
	*SharedAttributes
	// uses is the number of used positions. Spans get the attributes once, or again when there are more.
	uses      int
	positions [2]sharedPosition
}

type sharedPosition struct {
	// at is the number of own attributes before these, and count the number of shared ones until here.
	at, count int32
}

func (s *sharedOfSpan) used() []sharedPosition { return s.positions[:s.uses] }

func (s *sharedOfSpan) count() int {
	if s.uses == 0 {
		return 0
	}
	return int(s.positions[s.uses-1].count)
}

func (s *span) setShared(a *SharedAttributes, attributes []attribute.KeyValue) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	d := &s.data.shared
	if d.uses == len(d.positions) || d.uses > 0 && (a != d.SharedAttributes || len(attributes) < d.count()) || len(s.data.attributes)+len(attributes) > s.tracer.recorder.limits.AttributeCountLimit {
		s.copyShared()
		s.setAttributes(attributes)
		return
	}
	d.SharedAttributes = a
	d.positions[d.uses] = sharedPosition{at: int32(len(s.data.attributes)), count: int32(len(attributes))}
	d.uses++
}

// copyShared makes the shared attributes own ones, as if the span got each of them when it was set.
func (s *span) copyShared() {
	shared := s.data.shared
	if shared.uses == 0 {
		return
	}
	own := slices.Clone(s.data.attributes)
	s.data.attributes, s.data.shared = s.data.attributes[:0], sharedOfSpan{}
	shared.mu.Lock()
	all := shared.attributes
	shared.mu.Unlock()
	from := int32(0)
	for _, p := range shared.used() {
		s.setAttributes(own[from:p.at])
		s.setAttributes(all[:p.count])
		from = p.at
	}
	s.setAttributes(own[from:])
}

// replacesShared returns true if an own attribute has the key of a shared one.
func (d *spanData) replacesShared() bool {
	if d.shared.uses == 0 {
		return false
	}
	d.shared.mu.Lock()
	defer d.shared.mu.Unlock()
	for i := range d.attributes {
		key := d.attributes[i].Key
		if d.shared.keys&keyBit(key) != 0 && hasKey(d.shared.attributes[:d.shared.count()], key) {
			return true
		}
	}
	return false
}

// exportedAttributes returns the own and the shared attributes after the end.
func (d *spanData) exportedAttributes() []attribute.KeyValue {
	if d.shared.uses == 0 {
		return slices.Clone(d.attributes)
	}
	d.shared.mu.Lock()
	defer d.shared.mu.Unlock()
	shared := d.shared.attributes
	if d.shared.exported != nil {
		shared = d.shared.exported
	}
	all := make([]attribute.KeyValue, 0, len(d.attributes)+d.shared.count())
	from, count := int32(0), int32(0)
	for _, p := range d.shared.used() {
		all = append(all, d.attributes[from:p.at]...)
		all = append(all, shared[count:p.count]...)
		from, count = p.at, p.count
	}
	return append(all, d.attributes[from:]...)
}

// spanAttributes appends the own and the shared attributes.
func (e *otlpEncoder) spanAttributes(d *spanData) {
	if d.shared.uses == 0 {
		e.attributes(9, d.attributes)
		return
	}
	d.shared.mu.Lock()
	defer d.shared.mu.Unlock()
	from, start := int32(0), int32(0)
	for _, p := range d.shared.used() {
		e.attributes(9, d.attributes[from:p.at])
		end := d.shared.ends[p.count-1]
		e.b = append(e.b, d.shared.encoded[start:end]...)
		from, start = p.at, end
	}
	e.attributes(9, d.attributes[from:])
}
