package exporter

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	graphqlmetrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"go.uber.org/zap"
)

// mockSink is a simple sink that does nothing, for benchmarking
type mockSink struct {
	exportCount atomic.Int64
}

func (m *mockSink) Export(ctx context.Context, batch []*graphqlmetrics.SchemaUsageInfo) error {
	m.exportCount.Add(1)
	return nil
}

func (m *mockSink) Close(ctx context.Context) error {
	return nil
}

// BenchmarkExporterBatchBufferAllocation measures allocations when creating and recycling batch buffers
func BenchmarkExporterBatchBufferAllocation(b *testing.B) {
	logger := zap.NewNop()
	sink := &mockSink{}

	settings := &ExporterSettings{
		BatchSize:     100,
		QueueSize:     1000,
		Interval:      time.Second,
		ExportTimeout: time.Second,
		RetryOptions: RetryOptions{
			Enabled:     false,
			MaxRetry:    1,
			MaxDuration: time.Second,
			Interval:    time.Second,
		},
	}

	exporter, err := NewExporter(logger, sink, nil, settings)
	if err != nil {
		b.Fatal(err)
	}
	defer func() {
		_ = exporter.Shutdown(context.Background())
	}()

	b.ReportAllocs()

	for b.Loop() {
		// Get a buffer from the pool
		buffer := exporter.getBatchBuffer()

		// Simulate filling the buffer
		for range 10 {
			buffer = append(buffer, &graphqlmetrics.SchemaUsageInfo{})
		}

		// Return buffer to pool
		exporter.putBatchBuffer(buffer)
	}
}

// BenchmarkExporterHighThroughput simulates high-throughput usage
func BenchmarkExporterHighThroughput(b *testing.B) {
	logger := zap.NewNop()
	sink := &mockSink{}

	settings := &ExporterSettings{
		BatchSize:     100,
		QueueSize:     10000,
		Interval:      100 * time.Millisecond,
		ExportTimeout: time.Second,
		RetryOptions: RetryOptions{
			Enabled:     false,
			MaxRetry:    1,
			MaxDuration: time.Second,
			Interval:    time.Second,
		},
	}

	exporter, err := NewExporter(logger, sink, nil, settings)
	if err != nil {
		b.Fatal(err)
	}

	item := &graphqlmetrics.SchemaUsageInfo{
		OperationInfo: &graphqlmetrics.OperationInfo{
			Hash: "test-hash",
			Name: "TestOperation",
			Type: graphqlmetrics.OperationType_QUERY,
		},
	}

	b.ReportAllocs()

	for b.Loop() {
		exporter.Record(item, false)
	}

	// Shutdown to flush remaining items
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = exporter.Shutdown(ctx)
}

type batchSizeSink chan int

func (s batchSizeSink) Export(_ context.Context, batch []*graphqlmetrics.SchemaUsageInfo) error {
	s <- len(batch)
	return nil
}

func (s batchSizeSink) Close(context.Context) error { return nil }

// BenchmarkExporterBatchCycle measures recording and delivering one full batch.
func BenchmarkExporterBatchCycle(b *testing.B) {
	sink := make(batchSizeSink)
	settings := NewDefaultExporterSettings()
	settings.Interval = time.Hour
	exporter, err := NewExporter(zap.NewNop(), sink, nil, settings)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := exporter.Shutdown(context.Background()); err != nil {
			b.Fatal(err)
		}
	})

	item := &graphqlmetrics.SchemaUsageInfo{}
	sendBatch := func() {
		for range settings.BatchSize {
			if !exporter.Record(item, false) {
				b.Fatal("dropped record")
			}
		}
		if n := <-sink; n != settings.BatchSize {
			b.Fatalf("received %d records, want %d", n, settings.BatchSize)
		}
	}

	sendBatch()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		sendBatch()
	}
	b.ReportMetric(float64(settings.BatchSize), "records/op")
}

// BenchmarkExporterBufferGrowth measures allocations when buffers grow beyond initial capacity
func BenchmarkExporterBufferGrowth(b *testing.B) {
	logger := zap.NewNop()
	sink := &mockSink{}

	settings := &ExporterSettings{
		BatchSize:     100,
		QueueSize:     1000,
		Interval:      time.Second,
		ExportTimeout: time.Second,
		RetryOptions: RetryOptions{
			Enabled:     false,
			MaxRetry:    1,
			MaxDuration: time.Second,
			Interval:    time.Second,
		},
	}

	exporter, err := NewExporter(logger, sink, nil, settings)
	if err != nil {
		b.Fatal(err)
	}
	defer func() {
		_ = exporter.Shutdown(context.Background())
	}()

	b.ReportAllocs()

	for b.Loop() {
		// Get a buffer from the pool
		buffer := exporter.getBatchBuffer()

		// Fill to capacity (should not allocate)
		for j := 0; j < settings.BatchSize; j++ {
			buffer = append(buffer, &graphqlmetrics.SchemaUsageInfo{})
		}

		// Return buffer to pool
		exporter.putBatchBuffer(buffer)
	}
}

// BenchmarkExporterParallelRecords measures concurrent record operations
func BenchmarkExporterParallelRecords(b *testing.B) {
	benchmarkParallelRecords(b, 0)
}

// BenchmarkExporterParallelRecordsWithWork adds about 200 ns of local work per call.
func BenchmarkExporterParallelRecordsWithWork(b *testing.B) {
	benchmarkParallelRecords(b, 224)
}

func benchmarkParallelRecords(b *testing.B, iterations int) {
	logger := zap.NewNop()
	sink := &mockSink{}

	settings := &ExporterSettings{
		BatchSize:     100,
		QueueSize:     10000,
		Interval:      100 * time.Millisecond,
		ExportTimeout: time.Second,
		RetryOptions: RetryOptions{
			Enabled:     false,
			MaxRetry:    1,
			MaxDuration: time.Second,
			Interval:    time.Second,
		},
	}

	exporter, err := NewExporter(logger, sink, nil, settings)
	if err != nil {
		b.Fatal(err)
	}

	item := &graphqlmetrics.SchemaUsageInfo{
		OperationInfo: &graphqlmetrics.OperationInfo{
			Hash: "test-hash",
			Name: "TestOperation",
			Type: graphqlmetrics.OperationType_QUERY,
		},
	}

	for range settings.BatchSize {
		if !exporter.Record(item, false) {
			b.Fatal("warm-up record rejected")
		}
	}
	for sink.exportCount.Load() == 0 {
		runtime.Gosched()
	}
	var accepted atomic.Int64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		var count int64
		if iterations == 0 {
			for pb.Next() {
				if exporter.Record(item, false) {
					count++
				}
			}
		} else {
			var state uint64 = 1
			for pb.Next() {
				for range iterations {
					state = state*6364136223846793005 + 1
				}
				if exporter.Record(item, false) {
					count++
				}
			}
			runtime.KeepAlive(state)
		}
		accepted.Add(count)
	})
	b.StopTimer()
	b.ReportMetric(float64(accepted.Load())/b.Elapsed().Seconds(), "accepted/s")
	if err := exporter.Shutdown(context.Background()); err != nil {
		b.Fatal(err)
	}
}
