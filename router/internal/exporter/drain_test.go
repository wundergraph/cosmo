package exporter

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

type drainSink struct {
	release chan struct{}
	batches chan []int
	closed  chan int
}

func newDrainSink() *drainSink {
	return &drainSink{
		release: make(chan struct{}),
		batches: make(chan []int, 8),
		closed:  make(chan int, 1),
	}
}

func (s *drainSink) Export(_ context.Context, batch []int) error {
	<-s.release
	s.batches <- slices.Clone(batch)
	return nil
}

func (s *drainSink) Close(context.Context) error {
	s.closed <- len(s.batches)
	return nil
}

func TestShutdownWaitsForPartialBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Pause before the last batch is registered as an in-flight export.
		resume := make(chan struct{})
		core, logs := observer.New(zap.DebugLevel)
		logger := zap.New(core, zap.Hooks(func(entry zapcore.Entry) error {
			if entry.Message == "Preparing to send batch" {
				<-resume
			}
			return nil
		}))
		sink := newDrainSink()
		e, err := NewExporter(logger, sink, nil, NewDefaultExporterSettings())
		require.NoError(t, err)
		require.True(t, e.Record(42, false))
		synctest.Wait()

		done := make(chan error, 1)
		go func() { done <- e.Shutdown(t.Context()) }()
		time.Sleep(time.Second)
		synctest.Wait()
		closedEarly := len(sink.closed)
		close(resume)
		synctest.Wait()
		waiting := len(done) == 0 && len(sink.closed) == 0
		close(sink.release)
		require.NoError(t, <-done)
		require.Equal(t, 1, logs.FilterMessage("Preparing to send batch").Len())
		require.Zero(t, closedEarly, "sink closed with a partial batch still buffered")
		require.True(t, waiting, "shutdown finished while the last export was blocked")
		require.Equal(t, 1, <-sink.closed)
		require.Equal(t, []int{42}, <-sink.batches)
	})
}

func TestShutdownWaitsForSynchronousExport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := newDrainSink()
		release := sync.OnceFunc(func() { close(sink.release) })
		defer release()
		core, logs := observer.New(zap.DebugLevel)
		e, err := NewExporter(zap.New(core), sink, nil, NewDefaultExporterSettings())
		require.NoError(t, err)
		recorded := make(chan bool, 1)
		go func() { recorded <- e.Record(1, true) }()
		synctest.Wait()
		require.Empty(t, recorded)

		done := make(chan error, 1)
		go func() { done <- e.Shutdown(t.Context()) }()
		time.Sleep(time.Second)
		synctest.Wait()
		require.Empty(t, sink.closed)
		require.Empty(t, done)
		require.False(t, e.Record(2, false))
		require.False(t, e.Record(3, true))

		release()
		require.True(t, <-recorded)
		require.NoError(t, <-done)
		require.Equal(t, 1, <-sink.closed)
		require.Equal(t, []int{1}, <-sink.batches)
		require.Zero(t, logs.FilterMessage("Preparing to send batch").Len(), "the queue was empty")
	})
}

func TestShutdownDrainsQueuedBatchesWithOneExportSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := newDrainSink()
		release := sync.OnceFunc(func() { close(sink.release) })
		defer release()
		settings := NewDefaultExporterSettings()
		settings.BatchSize = 2
		settings.QueueSize = 3
		settings.MaxConcurrentExports = 1
		core, logs := observer.New(zap.WarnLevel)
		e, err := NewExporter(zap.New(core), sink, nil, settings)
		require.NoError(t, err)
		// One batch is in the sink and the next is waiting for its slot.
		for i := 1; i <= 4; i++ {
			require.True(t, e.Record(i, false))
			synctest.Wait()
		}
		for i := 5; i <= 7; i++ {
			require.True(t, e.Record(i, false))
		}
		require.False(t, e.Record(8, false))
		require.Equal(t, 1, logs.FilterMessage("Record: Queue is full, dropping item").Len())

		done := make(chan error, 1)
		go func() { done <- e.Shutdown(t.Context()) }()
		synctest.Wait()
		require.Empty(t, done)
		require.Empty(t, sink.closed)
		release()
		require.NoError(t, <-done)
		require.Equal(t, 4, <-sink.closed)
		require.Equal(t, []int{1, 2}, <-sink.batches)
		require.Equal(t, []int{3, 4}, <-sink.batches)
		require.Equal(t, []int{5, 6}, <-sink.batches)
		require.Equal(t, []int{7}, <-sink.batches)
	})
}

func TestShutdownCancelsExportsWaitingForASlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := newDrainSink()
		settings := NewDefaultExporterSettings()
		settings.BatchSize = 1
		settings.MaxConcurrentExports = 1
		core, logs := observer.New(zap.WarnLevel)
		e, err := NewExporter(zap.New(core), sink, nil, settings)
		require.NoError(t, err)
		require.True(t, e.Record(1, false))
		require.True(t, e.Record(2, false))
		synctest.Wait()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.ErrorIs(t, e.Shutdown(ctx), context.Canceled)
		require.Equal(t, 1, logs.FilterMessage("Shutdown cancelled by context").Len())
		synctest.Wait()
		closedEarly := len(sink.closed)
		close(sink.release)
		require.Zero(t, closedEarly, "first export is still in the sink")
		synctest.Wait()
		require.Equal(t, 1, <-sink.closed)
		require.Len(t, sink.batches, 1)
		require.Equal(t, []int{1}, <-sink.batches)
	})
}

func TestShutdownConcurrentAndRepeated(t *testing.T) {
	defer goleak.VerifyNone(t)
	synctest.Test(t, func(t *testing.T) {
		sink := newDrainSink()
		e, err := NewExporter(zap.NewNop(), sink, nil, NewDefaultExporterSettings())
		require.NoError(t, err)
		require.True(t, e.Record(42, false))
		done := make(chan error, 8)
		for range cap(done) {
			go func() { done <- e.Shutdown(t.Context()) }()
		}
		synctest.Wait()
		require.Empty(t, done)
		require.Empty(t, sink.closed)
		close(sink.release)
		for range cap(done) {
			require.NoError(t, <-done)
		}
		require.NoError(t, e.Shutdown(t.Context()))
		require.False(t, e.Record(1, false))
		require.False(t, e.Record(2, true))
		require.Len(t, sink.closed, 1)
		require.Equal(t, 1, <-sink.closed)
		require.Equal(t, []int{42}, <-sink.batches)
	})
}

type cancelOnCloseSink struct {
	*drainSink
	cancel context.CancelFunc
	finish chan struct{}
}

func (s *cancelOnCloseSink) Close(ctx context.Context) error {
	s.cancel()
	<-s.finish
	return ctx.Err()
}

func TestShutdownCompletedDrainWinsOverCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		sink := &cancelOnCloseSink{newDrainSink(), cancel, make(chan struct{})}
		close(sink.release)
		core, logs := observer.New(zap.WarnLevel)
		e, err := NewExporter(zap.New(core), sink, nil, NewDefaultExporterSettings())
		require.NoError(t, err)
		require.True(t, e.Record(1, false))
		done := make(chan error, 1)
		go func() { done <- e.Shutdown(ctx) }()
		<-ctx.Done()
		synctest.Wait()
		require.Empty(t, done)
		close(sink.finish)
		require.NoError(t, <-done)
		require.Equal(t, []int{1}, <-sink.batches)
		require.Equal(t, 1, logs.FilterMessage("Error closing sink").Len())
		require.Zero(t, logs.FilterMessage("Shutdown cancelled by context").Len())
	})
}

type retrySink struct {
	*drainSink
}

func (s *retrySink) Export(ctx context.Context, batch []int) error {
	if err := s.drainSink.Export(ctx, batch); err != nil {
		return err
	}
	if len(s.batches) == 1 {
		return context.DeadlineExceeded
	}
	return nil
}

func TestShutdownDuringRetryBackoff(t *testing.T) {
	defer goleak.VerifyNone(t)
	for _, force := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			sink := &retrySink{newDrainSink()}
			close(sink.release)
			settings := NewDefaultExporterSettings()
			settings.BatchSize = 1
			settings.RetryOptions.Interval = time.Hour
			settings.RetryOptions.MaxDuration = time.Hour
			core, logs := observer.New(zap.DebugLevel)
			e, err := NewExporter(zap.New(core), sink, nil, settings)
			require.NoError(t, err)
			require.True(t, e.Record(42, false))
			synctest.Wait()
			require.Equal(t, 1, logs.FilterMessage("Retrying export after backoff").Len())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if force {
				cancel()
				require.ErrorIs(t, e.Shutdown(ctx), context.Canceled)
				synctest.Wait()
				require.Len(t, sink.closed, 1, "shutdown left the retry asleep")
				time.Sleep(time.Hour)
				synctest.Wait()
				require.Equal(t, 1, <-sink.closed)
				require.Len(t, sink.batches, 1, "retried after Close")
			} else {
				require.NoError(t, e.Shutdown(ctx))
				require.Equal(t, 2, <-sink.closed)
				require.Equal(t, []int{42}, <-sink.batches)
			}
			require.Equal(t, []int{42}, <-sink.batches)
		})
	}
}

func TestShutdownCancelsBeforeSinkCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resume := make(chan struct{})
		core, logs := observer.New(zap.DebugLevel)
		logger := zap.New(core, zap.Hooks(func(entry zapcore.Entry) error {
			if entry.Message == "Exporting batch" {
				<-resume
			}
			return nil
		}))
		sink := newDrainSink()
		close(sink.release)
		e, err := NewExporter(logger, sink, nil, NewDefaultExporterSettings())
		require.NoError(t, err)
		recorded := make(chan bool, 1)
		go func() { recorded <- e.Record(1, true) }()
		synctest.Wait()
		require.Equal(t, 1, logs.FilterMessage("Exporting batch").Len())
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.ErrorIs(t, e.Shutdown(ctx), context.Canceled)
		close(resume)
		require.True(t, <-recorded)
		synctest.Wait()
		require.Zero(t, <-sink.closed)
		require.Empty(t, sink.batches)
	})
}

type trackingSink struct {
	mu         sync.Mutex
	delivered  []int
	closes     int
	afterClose bool
}

func (s *trackingSink) Export(_ context.Context, batch []int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closes != 0 {
		s.afterClose = true
	}
	s.delivered = append(s.delivered, batch...)
	return nil
}

func (s *trackingSink) Close(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closes++
	return nil
}

func TestShutdownRacingWriters(t *testing.T) {
	defer goleak.VerifyNone(t)
	const writers, records = 12, 128
	settings := NewDefaultExporterSettings()
	settings.BatchSize = 5
	settings.QueueSize = 8
	settings.MaxConcurrentExports = 2
	for range 24 {
		sink := &trackingSink{}
		e, err := NewExporter(zap.NewNop(), sink, nil, settings)
		require.NoError(t, err)
		var accepted [writers * records]bool
		var ready, finished sync.WaitGroup
		ready.Add(writers)
		race := make(chan struct{})
		closed := make(chan struct{})
		for writer := range writers {
			finished.Go(func() {
				for j := range records {
					if j == records/4 {
						ready.Done()
						<-race
					}
					if j == records-1 {
						<-closed
					}
					id := writer*records + j
					accepted[id] = e.Record(id, (j+writer)%4 == 0)
				}
			})
		}
		ready.Wait()
		close(race)
		runtime.Gosched()
		err = e.Shutdown(t.Context())
		close(closed)
		finished.Wait()
		require.NoError(t, err)

		var want []int
		for id, ok := range accepted {
			if ok {
				want = append(want, id)
			}
		}
		sink.mu.Lock()
		got, closes, late := slices.Clone(sink.delivered), sink.closes, sink.afterClose
		sink.mu.Unlock()
		require.Equal(t, 1, closes)
		require.False(t, late, "Export after Close")
		slices.Sort(got)
		require.Equal(t, want, got, "each accepted ID must appear exactly once")
	}
}

func TestShutdownAfterIntervalFlush(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := newDrainSink()
		close(sink.release)
		settings := NewDefaultExporterSettings()
		settings.BatchSize = 3
		settings.MaxConcurrentExports = 1
		core, logs := observer.New(zap.DebugLevel)
		e, err := NewExporter(zap.New(core), sink, nil, settings)
		require.NoError(t, err)
		for i := 1; i <= 4; i++ {
			require.True(t, e.Record(i, false))
		}
		synctest.Wait()
		require.Len(t, sink.batches, 1)
		time.Sleep(settings.Interval)
		synctest.Wait()
		require.Len(t, sink.batches, 2)
		require.True(t, e.Record(5, false))
		require.NoError(t, e.Shutdown(t.Context()))
		require.Equal(t, 3, <-sink.closed)
		require.Equal(t, []int{1, 2, 3}, <-sink.batches)
		require.Equal(t, []int{4}, <-sink.batches)
		require.Equal(t, []int{5}, <-sink.batches)
		require.Equal(t, 1, logs.FilterMessage("Buffer full, sending batch").FilterField(zap.Int("batch_size", 3)).Len())
		for _, msg := range []string{"Preparing to send batch", "Exporting batch", "Successfully exported batch"} {
			require.Equal(t, 3, logs.FilterMessage(msg).Len(), msg)
		}
	})
}
