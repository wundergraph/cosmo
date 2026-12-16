package logging

import (
	"runtime"
	"testing"
	"time"
)

// Time a pair of writes and separately measure how long the first caller
// stays in Write after the sink has accepted its record.
func BenchmarkAccessLogHandoff(b *testing.B) {
	first, second := []byte("first\n"), []byte("second\n")
	start := make(chan struct{})
	done := make(chan error)
	var accepted time.Time
	ws := &coalescingWriteSyncer{}
	ws.sink = testSink{write: func(p []byte) (int, error) {
		if p[0] == 'f' {
			start <- struct{}{}
			for {
				ws.mu.Lock()
				queued := ws.tail != &ws.direct
				ws.mu.Unlock()
				if queued {
					break
				}
				runtime.Gosched()
			}
			accepted = time.Now()
		} else {
			time.Sleep(time.Millisecond)
		}
		return len(p), nil
	}}
	go func() {
		defer close(done)
		for range start {
			_, err := ws.Write(second)
			done <- err
		}
	}()
	defer func() {
		close(start)
		<-done
	}()

	pair := func() time.Duration {
		_, err := ws.Write(first)
		elapsed := time.Since(accepted)
		if err != nil {
			b.Fatal(err)
		}
		if err := <-done; err != nil {
			b.Fatal(err)
		}
		return elapsed
	}
	pair()
	var wait time.Duration
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		wait += pair()
	}
	b.ReportMetric(float64(wait.Nanoseconds())/float64(b.N), "ns/first-return")
}
