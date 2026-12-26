package trace

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protowire"
)

const (
	maxExportBatchSize = 512
	// maxQueuedSpans wait for the export, and others are dropped. The 2048 of the SDK are full after
	// 25 ms at 5,500 requests per second, and one upload can take longer. An encoded span needs less
	// memory than one of the SDK.
	maxQueuedSpans    = 8192
	maxQueuedSDKSpans = 2048
	// maxQueuedBytes is the limit for more spans than the SDK would keep, so that large ones don't need
	// more memory because of the longer queue.
	maxQueuedBytes = 4 << 20
	// maxFreeBatches are kept for the next spans, and not all of a queue that was full once.
	maxFreeBatches = 4
	// A batch with more is not reused, so that unusual spans don't stay in memory.
	maxReusedBytes     = 1 << 20
	maxReusedSpanBytes = 1 << 16
	maxReusedScopes    = 16
)

// otlpBatcher exports spans in batches like the batch processor of the SDK, but encodes each span
// when it ends. The spans of the SDK go to its own batch processor, because processors of modules run
// later and can still change the attributes.
type otlpBatcher struct {
	client        otlptrace.Client
	resource      *resource.Resource
	batchTimeout  time.Duration
	exportTimeout time.Duration
	// sampler is nil if the exporter gets all traces.
	sampler sdktrace.Sampler
	// other exports the spans of the SDK, and what the encoder does not support.
	other sdktrace.SpanProcessor
	// head and tail are the encoded resource before and after the spans.
	head, tail []byte
	// otherResource is set if the encoder does not support the resource.
	otherResource bool

	mu sync.Mutex
	// queue has full batches, and the last one can be filled.
	queue  []*spanBatch
	queued int
	// queuedBytes has the encoded spans of queued.
	queuedBytes int
	free        []*spanBatch
	stopped     bool

	full  chan struct{}
	flush chan flushRequest
	stop  chan struct{}
	done  chan struct{}
	// stopErr can be read after done.
	stopErr error
	// encoded is the memory of the last request. Only the goroutine of run uses it.
	encoded []byte
}

type flushRequest struct {
	ctx    context.Context
	result chan error
}

// spanBatch has the encoded spans of each scope.
type spanBatch struct {
	scopes []scopeSpans
	count  int
}

type scopeSpans struct {
	scope instrumentation.Scope
	// head and tail are the encoded scope before and after the spans.
	head, tail []byte
	spans      []byte
}

func newOTLPBatcher(exporter *otlpExporter, r *resource.Resource, batchTimeout, exportTimeout time.Duration, sampler sdktrace.Sampler) *otlpBatcher {
	var head, tail otlpEncoder
	head.resource(r)
	tail.string(3, r.SchemaURL())
	b := &otlpBatcher{
		client: exporter.client, resource: r, batchTimeout: batchTimeout, exportTimeout: exportTimeout, sampler: sampler,
		other: sdktrace.NewBatchSpanProcessor(exporter, sdktrace.WithBatchTimeout(batchTimeout), sdktrace.WithExportTimeout(exportTimeout),
			sdktrace.WithMaxExportBatchSize(maxExportBatchSize), sdktrace.WithMaxQueueSize(maxQueuedSDKSpans)),
		head: head.b, tail: tail.b, otherResource: head.unsupported || tail.unsupported,
		full: make(chan struct{}, 1), flush: make(chan flushRequest), stop: make(chan struct{}), done: make(chan struct{}),
	}
	go b.run()
	return b
}

var spanEncoders = sync.Pool{New: func() any { return new(otlpEncoder) }}

// batchedSpan encodes a span as it is in a batch, and returns its encoded attributes.
func (e *otlpEncoder) batchedSpan(d *spanData) (attributes []byte) {
	e.b, e.unsupported = e.b[:0], false
	start := e.begin(2)
	e.span(d)
	e.end(start)
	return e.b[len(e.b)-e.attributesFrom : len(e.b)-e.attributesTo]
}

func (e *otlpEncoder) release() {
	if cap(e.b) <= maxReusedSpanBytes {
		spanEncoders.Put(e)
	}
}

// add gets the span also encoded, because each exporter has its own batcher.
func (b *otlpBatcher) add(d *spanData, scope instrumentation.Scope, e *otlpEncoder) {
	if !b.samples(d.spanContext) {
		return
	}
	if b.otherResource || e.unsupported || !b.addEncoded(scope, e.b) {
		b.other.OnEnd(d.snapshot(b.resource, scope))
	}
}

func (b *otlpBatcher) samples(s oteltrace.SpanContext) bool {
	return b.sampler == nil || b.sampler.ShouldSample(sdktrace.SamplingParameters{ParentContext: context.Background(), TraceID: s.TraceID()}).Decision == sdktrace.RecordAndSample
}

// addEncoded returns false if the encoder does not support the scope.
func (b *otlpBatcher) addEncoded(scope instrumentation.Scope, span []byte) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped || b.queued >= maxQueuedSpans || b.queued >= maxQueuedSDKSpans && b.queuedBytes+len(span) > maxQueuedBytes {
		return true
	}
	var batch *spanBatch
	if len(b.queue) > 0 && b.queue[len(b.queue)-1].count < maxExportBatchSize {
		batch = b.queue[len(b.queue)-1]
		if !batch.add(scope, span) {
			return false
		}
	} else {
		batch = b.newBatch()
		if !batch.add(scope, span) {
			b.free = append(b.free, batch)
			return false
		}
		b.queue = append(b.queue, batch)
	}
	b.queued++
	b.queuedBytes += len(span)
	if batch.count == maxExportBatchSize {
		b.signalFull()
	}
	return true
}

// newBatch must be called with the lock.
func (b *otlpBatcher) newBatch() *spanBatch {
	if len(b.free) == 0 {
		return &spanBatch{}
	}
	batch := b.free[len(b.free)-1]
	b.free = b.free[:len(b.free)-1]
	return batch
}

func (b *otlpBatcher) signalFull() {
	select {
	case b.full <- struct{}{}:
	default:
	}
}

// add returns false if the encoder does not support the scope.
func (b *spanBatch) add(scope instrumentation.Scope, span []byte) bool {
	for i := range b.scopes {
		if b.scopes[i].scope == scope {
			b.scopes[i].spans = append(b.scopes[i].spans, span...)
			b.count++
			return true
		}
	}
	var head, tail otlpEncoder
	head.scope(scope)
	tail.string(3, scope.SchemaURL)
	if head.unsupported || tail.unsupported {
		return false
	}
	b.scopes = append(b.scopes, scopeSpans{scope: scope, head: head.b, tail: tail.b, spans: append([]byte(nil), span...)})
	b.count++
	return true
}

func (b *spanBatch) reset() {
	b.count = 0
	size := 0
	for i := range b.scopes {
		s := &b.scopes[i]
		size += cap(s.head) + cap(s.spans) + cap(s.tail)
	}
	if size > maxReusedBytes || len(b.scopes) > maxReusedScopes {
		b.scopes = nil
		return
	}
	for i := range b.scopes {
		b.scopes[i].spans = b.scopes[i].spans[:0]
	}
}

func (b *otlpBatcher) run() {
	defer close(b.done)
	timer := time.NewTimer(b.batchTimeout)
	defer timer.Stop()
	for {
		select {
		case <-b.full:
			b.report(b.export(context.Background(), b.take(maxExportBatchSize)...))
		case <-timer.C:
			b.report(b.export(context.Background(), b.take(1)...))
		case f := <-b.flush:
			f.result <- b.exportQueue(f.ctx)
		case <-b.stop:
			// This goroutine also stops the client, so that it does not happen before the last export
			// when the caller does not wait for it any longer.
			for _, batch := range b.takeAll() {
				b.report(b.export(context.Background(), batch))
			}
			// Each upload has its own timeout.
			b.stopErr = b.other.Shutdown(context.Background())
			return
		}
		timer.Reset(b.batchTimeout)
	}
}

func (b *otlpBatcher) report(err error) {
	if err != nil {
		otel.Handle(err)
	}
}

// take returns the first batch if it has enough spans, and the full ones behind it that fit in the
// same request. On a busy router each upload waits long for the scheduler, so that one batch at a time
// would be too slow for the spans of a burst.
func (b *otlpBatcher) take(minSpans int) []*spanBatch {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, size := 0, len(b.head)+len(b.tail)
	for n < len(b.queue) {
		batch := b.queue[n]
		size += batch.size()
		// A batch with others behind it gets no more spans.
		if n+1 == len(b.queue) && batch.count < minSpans || n > 0 && size > maxReusedBytes {
			break
		}
		n++
		minSpans = maxExportBatchSize
	}
	batches := slices.Clone(b.queue[:n])
	b.queue = slices.Delete(b.queue, 0, n)
	if len(b.queue) > 1 || len(b.queue) == 1 && b.queue[0].count == maxExportBatchSize {
		b.signalFull()
	}
	return batches
}

// takeAll returns all batches. They count as queued until their export starts.
func (b *otlpBatcher) takeAll() []*spanBatch {
	b.mu.Lock()
	defer b.mu.Unlock()
	batches := b.queue
	b.queue = nil
	return batches
}

// exportQueue exports the spans that are queued now, and not those that other requests add meanwhile.
func (b *otlpBatcher) exportQueue(ctx context.Context) error {
	batches := b.takeAll()
	var err error
	for i, batch := range batches {
		if ctx.Err() != nil {
			// The next export takes the others.
			b.putBack(batches[i:])
			break
		}
		err = errors.Join(err, b.export(ctx, batch))
	}
	return err
}

func (b *otlpBatcher) putBack(batches []*spanBatch) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.queue = append(batches, b.queue...)
	b.signalFull()
}

func (b *otlpBatcher) export(ctx context.Context, batches ...*spanBatch) error {
	if len(batches) == 0 {
		return nil
	}
	if b.exportTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, b.exportTimeout, errors.New("processor export timeout"))
		defer cancel()
	}
	size := len(b.head) + len(b.tail)
	for _, batch := range batches {
		size += batch.size()
	}
	b.encoded = append(slices.Grow(b.encoded[:0], size), b.head...)
	b.encoded = append(appendScopes(b.encoded, batches), b.tail...)
	encoded := &tracepb.ResourceSpans{}
	encoded.ProtoReflect().SetUnknown(b.encoded)
	if cap(b.encoded) > maxReusedBytes {
		b.encoded = nil
	}
	b.mu.Lock()
	for _, batch := range batches {
		b.queued -= batch.count
		b.queuedBytes -= batch.spanBytes()
		batch.reset()
		if len(b.free) < maxFreeBatches {
			b.free = append(b.free, batch)
		}
	}
	b.mu.Unlock()
	return exportError(b.client.UploadTraces(ctx, []*tracepb.ResourceSpans{encoded}))
}

func (b *spanBatch) spanBytes() int {
	size := 0
	for i := range b.scopes {
		size += len(b.scopes[i].spans)
	}
	return size
}

// size returns the bytes that a batch needs in a request, or a little more.
func (b *spanBatch) size() int {
	size := 0
	for i := range b.scopes {
		s := &b.scopes[i]
		size += len(s.head) + len(s.spans) + len(s.tail) + 1 + binary.MaxVarintLen64
	}
	return size
}

// appendScopes appends a ScopeSpans message for each scope.
func appendScopes(buffer []byte, batches []*spanBatch) []byte {
	var done []instrumentation.Scope
	for i, batch := range batches {
		for j := range batch.scopes {
			s := &batch.scopes[j]
			if slices.Contains(done, s.scope) {
				continue
			}
			done = append(done, s.scope)
			size := 0
			for _, other := range batches[i:] {
				size += len(other.spansOf(s.scope))
			}
			if size == 0 {
				continue
			}
			buffer = protowire.AppendTag(buffer, 2, protowire.BytesType)
			buffer = protowire.AppendVarint(buffer, uint64(len(s.head)+size+len(s.tail)))
			buffer = append(buffer, s.head...)
			for _, other := range batches[i:] {
				buffer = append(buffer, other.spansOf(s.scope)...)
			}
			buffer = append(buffer, s.tail...)
		}
	}
	return buffer
}

func (b *spanBatch) spansOf(scope instrumentation.Scope) []byte {
	for i := range b.scopes {
		if b.scopes[i].scope == scope {
			return b.scopes[i].spans
		}
	}
	return nil
}

func (b *otlpBatcher) OnStart(context.Context, sdktrace.ReadWriteSpan) {}

func (b *otlpBatcher) OnEnd(s sdktrace.ReadOnlySpan) {
	if b.samples(s.SpanContext()) {
		b.other.OnEnd(s)
	}
}

func (b *otlpBatcher) ForceFlush(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	result := make(chan error, 1)
	select {
	case b.flush <- flushRequest{ctx, result}:
	case <-b.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-result:
		return errors.Join(err, b.other.ForceFlush(ctx))
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *otlpBatcher) Shutdown(ctx context.Context) error {
	b.mu.Lock()
	stopped := b.stopped
	b.stopped = true
	b.mu.Unlock()
	if stopped {
		return nil
	}
	close(b.stop)
	select {
	case <-b.done:
		return b.stopErr
	case <-ctx.Done():
		return ctx.Err()
	}
}
