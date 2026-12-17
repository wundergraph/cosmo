package exporter

import (
	"context"
	"fmt"
	"math/rand/v2"
	"runtime"
	"sync"
	"time"

	"github.com/cloudflare/backoff"
	"go.uber.org/atomic"
	"go.uber.org/zap"
	"golang.org/x/sync/semaphore"
)

// Exporter is a generic, thread-safe batch exporter that queues items and sends them
// to a sink in batches at regular intervals or when the batch size is reached.
// It supports configurable retry logic and graceful shutdown.
type Exporter[T any] struct {
	settings         *ExporterSettings
	logger           *zap.Logger
	sink             Sink[T]
	isRetryableError SinkErrorHandler
	stopping         atomic.Bool
	stopOnce         sync.Once
	closeCtx         context.Context
	queue            chan T
	active           *atomic.Int64
	done             chan struct{}
	batchBufferPool  *sync.Pool          // Pool for batch slice buffers to reduce allocations
	exportSema       *semaphore.Weighted // Bounds the number of concurrent in-flight export goroutines

	exportRequestContext    context.Context
	cancelAllExportRequests context.CancelFunc

	// Record only needs to synchronize with Shutdown. Spread readers over
	// separate cache lines so producers don't all update one reader count.
	admission [64]struct {
		sync.RWMutex
		_ [64]byte
	}
}

type RetryOptions struct {
	Enabled     bool
	MaxDuration time.Duration
	Interval    time.Duration
	MaxRetry    int
}

const (
	defaultExportTimeout          = time.Duration(10) * time.Second
	defaultExportRetryMaxDuration = time.Duration(10) * time.Second
	defaultExportRetryInterval    = time.Duration(5) * time.Second
	defaultExportMaxRetryAttempts = 5
	defaultMaxBatchItems          = 1024
	defaultMaxQueueSize           = 1024 * 10
	defaultBatchInterval          = time.Duration(10) * time.Second
	defaultMaxConcurrentExports   = 100
)

type ExporterSettings struct {
	// BatchSize is the maximum number of items to be sent in a single batch.
	BatchSize int
	// QueueSize is the maximum number of items allowed in queue at a given time.
	QueueSize int
	// Interval is the interval at which the queue is flushed.
	Interval time.Duration
	// Retry is the retry options for the exporter.
	RetryOptions RetryOptions
	// ExportTimeout is the timeout for the export request.
	ExportTimeout time.Duration
	// MaxConcurrentExports caps the number of in-flight export goroutines.
	// When <= 0, defaultMaxConcurrentExports is used. Bounding this prevents a slow
	// or failing sink from accumulating unbounded retrying batches in memory.
	MaxConcurrentExports int
}

func NewDefaultExporterSettings() *ExporterSettings {
	return &ExporterSettings{
		BatchSize:            defaultMaxBatchItems,
		QueueSize:            defaultMaxQueueSize,
		Interval:             defaultBatchInterval,
		ExportTimeout:        defaultExportTimeout,
		MaxConcurrentExports: defaultMaxConcurrentExports,
		RetryOptions: RetryOptions{
			Enabled:     true,
			MaxRetry:    defaultExportMaxRetryAttempts,
			MaxDuration: defaultExportRetryMaxDuration,
			Interval:    defaultExportRetryInterval,
		},
	}
}

// NewExporter creates a new generic batch exporter.
// The sink is responsible for actually sending the batches to their destination.
// The isRetryableError function determines whether failed exports should be retried.
// If isRetryableError is nil, all errors are considered retryable.
func NewExporter[T any](logger *zap.Logger, sink Sink[T], isRetryableError SinkErrorHandler, settings *ExporterSettings) (*Exporter[T], error) {
	if sink == nil {
		return nil, fmt.Errorf("sink cannot be nil")
	}

	ctx, cancel := context.WithCancel(context.Background())

	// Default error handler treats all errors as retryable
	if isRetryableError == nil {
		isRetryableError = func(err error) bool { return true }
	}

	// Bound concurrent exports; fall back to the default when unset so callers
	// that construct ExporterSettings directly don't get an unbounded pipeline.
	maxConcurrentExports := settings.MaxConcurrentExports
	if maxConcurrentExports <= 0 {
		maxConcurrentExports = defaultMaxConcurrentExports
	}

	e := &Exporter[T]{
		logger:                  logger.With(zap.String("component", "exporter")),
		settings:                settings,
		sink:                    sink,
		isRetryableError:        isRetryableError,
		queue:                   make(chan T, settings.QueueSize),
		active:                  atomic.NewInt64(1), // Count the queue consumer until it dispatches the last batch.
		done:                    make(chan struct{}),
		exportSema:              semaphore.NewWeighted(int64(maxConcurrentExports)),
		exportRequestContext:    ctx,
		cancelAllExportRequests: cancel,
		batchBufferPool: &sync.Pool{
			New: func() any {
				// Pre-allocate slice with batch size capacity
				buffer := make([]T, 0, settings.BatchSize)
				return &buffer
			},
		},
	}
	if err := e.validate(); err != nil {
		return nil, err
	}
	go e.start()
	return e, nil
}

func (e *Exporter[T]) validate() error {
	if e.settings.BatchSize <= 0 {
		return fmt.Errorf("batch size must be positive")
	}

	if e.settings.QueueSize <= 0 {
		return fmt.Errorf("queue size must be positive")
	}

	if e.settings.Interval <= 0 {
		return fmt.Errorf("interval must be positive")
	}

	if e.settings.ExportTimeout <= 0 {
		return fmt.Errorf("export timeout must be positive")
	}

	if e.settings.RetryOptions.MaxDuration <= 0 {
		return fmt.Errorf("retry max duration must be positive")
	}

	if e.settings.RetryOptions.Interval <= 0 {
		return fmt.Errorf("retry interval must be positive")
	}

	if e.settings.RetryOptions.MaxRetry <= 0 {
		return fmt.Errorf("retry max retry must be positive")
	}

	return nil
}

// getBatchBuffer retrieves a batch buffer from the pool.
// The returned buffer is ready to use with zero length and appropriate capacity.
func (e *Exporter[T]) getBatchBuffer() []T {
	bufferPtr := e.batchBufferPool.Get().(*[]T)
	buffer := *bufferPtr
	// Ensure the buffer is empty (should already be, but be defensive)
	return buffer[:0]
}

// putBatchBuffer returns a batch buffer to the pool for reuse.
// Element references are cleared and the slice is reset to zero length before pooling.
func (e *Exporter[T]) putBatchBuffer(buffer []T) {
	// Drop buffers that grew beyond the configured batch size instead of pooling
	// them, so the pool doesn't retain oversized backing arrays indefinitely.
	if cap(buffer) > e.settings.BatchSize {
		return
	}
	// Clear element references before pooling. Reslicing to [:0] only changes the
	// length: the backing array still holds the (already-exported) item pointers,
	// and the GC scans the full capacity, so without this the pooled buffer would
	// pin every item from the last batch until those slots are overwritten.
	clear(buffer)
	buffer = buffer[:0]
	e.batchBufferPool.Put(&buffer)
}

func (e *Exporter[T]) finished() {
	if e.active.Dec() == 0 {
		// The last task owns Close even if the shutdown caller already timed out.
		e.cancelAllExportRequests()
		if err := e.sink.Close(e.closeCtx); err != nil {
			e.logger.Error("Error closing sink", zap.Error(err))
		}
		e.closeCtx = nil
		e.logger.Debug("Shutdown complete")
		close(e.done)
	}
}

// Record adds an item to the export queue.
// If synchronous is true, the item is sent immediately in the current goroutine.
// Otherwise, it's added to the queue for batch processing.
// Returns false if the queue is full or if the exporter is shutting down.
func (e *Exporter[T]) Record(item T, synchronous bool) bool {
	// Choose the shard before checking capacity to keep the check close
	// to the send. A full queue needs no lock. Another writer can still
	// take the last slot, so the send must remain non-blocking.
	gate := &e.admission[rand.Uint32()%uint32(len(e.admission))]
	if synchronous || len(e.queue) < e.settings.QueueSize {
		gate.RLock()
		if e.stopping.Load() {
			gate.RUnlock()
			return false
		}
		if synchronous {
			e.active.Inc()
			gate.RUnlock()
			defer e.finished()
			_ = e.exportBatch([]T{item})
			return true
		}
		var queued bool
		select {
		case e.queue <- item:
			queued = true
		default:
		}
		gate.RUnlock()
		if queued {
			return true
		}
	}
	e.logger.Warn("Record: Queue is full, dropping item")
	return false
}

// exportBatch sends a batch of items to the sink with timeout handling.
func (e *Exporter[T]) exportBatch(batch []T) error {
	if len(batch) == 0 {
		return nil
	}

	if entry := e.logger.Check(zap.DebugLevel, "Exporting batch"); entry != nil {
		entry.Write(zap.Int("size", len(batch)))
	}

	ctx := e.exportRequestContext
	if e.settings.ExportTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(e.exportRequestContext, e.settings.ExportTimeout)
		defer cancel()
	}

	if err := e.exportRequestContext.Err(); err != nil {
		return err
	}
	err := e.sink.Export(ctx, batch)
	if err != nil {
		e.logger.Debug("Failed to export batch", zap.Error(err), zap.Int("batch_size", len(batch)))
		return err
	}

	if entry := e.logger.Check(zap.DebugLevel, "Successfully exported batch"); entry != nil {
		entry.Write(zap.Int("batch_size", len(batch)))
	}
	return nil
}

// prepareAndSendBatch starts a goroutine to export the batch with retry logic.
// The goroutine takes ownership of the batch slice and will return it to the pool when done.
func (e *Exporter[T]) prepareAndSendBatch(batch []T) {
	if entry := e.logger.Check(zap.DebugLevel, "Preparing to send batch"); entry != nil {
		entry.Write(zap.Int("batch_size", len(batch)))
	}
	// Acquire a slot before spawning the goroutine. When all slots are taken this
	// blocks the queue consumer, applying backpressure all the way
	// up to Record's queue instead of accumulating retrying batches in memory.
	// The context is only cancelled on forced shutdown, in which case exports would
	// fail anyway: return the buffer to the pool and drop the batch.
	if err := e.exportSema.Acquire(e.exportRequestContext, 1); err != nil {
		e.logger.Debug("Skipping batch export, exporter is shutting down", zap.Error(err))
		e.putBatchBuffer(batch)
		return
	}
	e.active.Inc()
	go func() {
		defer e.finished()
		defer e.exportSema.Release(1) // Release the slot once the export (and any retries) completes
		defer e.putBatchBuffer(batch) // Return buffer to pool after export completes
		e.exportBatchWithRetry(batch)
	}()
}

// exportBatchWithRetry attempts to export a batch with exponential backoff retry logic.
func (e *Exporter[T]) exportBatchWithRetry(batch []T) {
	b := backoff.New(e.settings.RetryOptions.MaxDuration, e.settings.RetryOptions.Interval)

	err := e.exportBatch(batch)
	if err == nil {
		return
	}

	// Check if error is retryable
	if !e.isRetryableError(err) {
		e.logger.Error("Failed to export batch with non-retryable error",
			zap.Error(err),
			zap.Int("batch_size", len(batch)),
		)
		return
	}

	if !e.settings.RetryOptions.Enabled {
		e.logger.Error("Failed to export batch, retries disabled",
			zap.Error(err),
			zap.Int("batch_size", len(batch)),
		)
		return
	}

	var retry int
	var lastErr error

	for retry < e.settings.RetryOptions.MaxRetry {
		retry++

		// Wait for the specified backoff period
		sleepDuration := b.Duration()

		e.logger.Debug("Retrying export after backoff",
			zap.Int("batch_size", len(batch)),
			zap.Int("retry", retry),
			zap.Duration("sleep", sleepDuration),
		)

		select {
		case <-e.exportRequestContext.Done():
			return
		case <-time.After(sleepDuration):
		}

		err = e.exportBatch(batch)
		if err == nil {
			e.logger.Debug("Export succeeded after retry", zap.Int("retry", retry))
			return
		}

		// Check if the new error is retryable
		if !e.isRetryableError(err) {
			e.logger.Error("Failed to export batch with non-retryable error during retry",
				zap.Error(err),
				zap.Int("batch_size", len(batch)),
				zap.Int("retry", retry),
			)
			return
		}

		lastErr = err
	}

	e.logger.Error("Failed to export batch after all retries",
		zap.Error(lastErr),
		zap.Int("batch_size", len(batch)),
		zap.Int("retries", retry),
	)
}

// start starts the exporter and blocks until the exporter is shutdown.
func (e *Exporter[T]) start() {
	defer e.finished()
	e.logger.Debug("Starting exporter")
	ticker := time.NewTicker(e.settings.Interval)
	defer func() {
		ticker.Stop()
		e.logger.Debug("Exporter stopped")
	}()

	// Limit each burst to one item per logical processor so a busy queue
	// still checks the flush interval regularly, even with large batches.
	burst := runtime.GOMAXPROCS(0)
	var buffer []T

	for {
		if buffer == nil {
			// Get a buffer from the pool instead of allocating
			buffer = e.getBatchBuffer()
		}
		select {
		case <-ticker.C:
			e.logger.Debug("Tick: flushing buffer", zap.Int("buffer_size", len(buffer)))
			if len(buffer) > 0 {
				e.prepareAndSendBatch(buffer)
				// Ownership transferred to goroutine, get a new buffer
				buffer = nil
			}
		case item, ok := <-e.queue:
			if !ok {
				if len(buffer) > 0 {
					e.prepareAndSendBatch(buffer)
				}
				return
			}
			buffer = append(buffer, item)
			// Only this worker receives, so these reads cannot block.
			for range min(burst-1, len(e.queue), e.settings.BatchSize-len(buffer)) {
				buffer = append(buffer, <-e.queue)
			}
			if len(buffer) == e.settings.BatchSize {
				if entry := e.logger.Check(zap.DebugLevel, "Buffer full, sending batch"); entry != nil {
					entry.Write(zap.Int("batch_size", len(buffer)))
				}
				e.prepareAndSendBatch(buffer)
				// Ownership transferred to goroutine, get a new buffer
				buffer = nil
			}
		}
	}
}

// Shutdown gracefully shuts down the exporter.
// It stops accepting new items, drains the queue, waits for in-flight batches to complete,
// and closes the sink once. Cancellation interrupts retries and returns without
// waiting for a blocked Export. The last active task still closes the sink.
func (e *Exporter[T]) Shutdown(ctx context.Context) error {
	e.stopOnce.Do(func() {
		e.logger.Debug("Shutdown started")
		e.closeCtx = ctx
		e.stopping.Store(true)
		// Any writer that saw an open queue under its lock must finish the
		// send or register its synchronous export before we close the queue.
		for i := range e.admission {
			e.admission[i].Lock()
		}
		close(e.queue)
		for i := range e.admission {
			e.admission[i].Unlock()
		}
	})

	select {
	case <-e.done:
		return nil
	case <-ctx.Done():
		if e.active.Load() == 0 {
			// The drain won the race. Wait for Close to finish.
			<-e.done
			return nil
		}
		e.cancelAllExportRequests()
		e.logger.Warn("Shutdown cancelled by context", zap.Error(ctx.Err()))
		return ctx.Err()
	}
}
