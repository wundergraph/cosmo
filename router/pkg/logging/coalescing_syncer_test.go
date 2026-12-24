package logging

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

type testSink struct {
	write func([]byte) (int, error)
	sync  func() error
}

func (s testSink) Write(p []byte) (int, error) { return s.write(p) }
func (s testSink) Sync() error                 { return s.sync() }

type writeResult struct {
	n   int
	err error
}

// Wait until this caller has joined the queue behind a blocked sink.
func enqueue(t *testing.T, ws zapcore.WriteSyncer, record string) <-chan writeResult {
	t.Helper()
	done := make(chan writeResult, 1)
	go func() {
		if record == "" {
			done <- writeResult{err: ws.Sync()}
			return
		}
		p := []byte(record)
		n, err := ws.Write(p)
		clear(p)
		done <- writeResult{n, err}
	}()
	synctest.Wait()
	require.Empty(t, done)
	return done
}

func TestCoalescingSyncerOrdersCompleteRecordsAndSync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls []string
		release := make(chan struct{})
		syncErr := errors.New("sync failed")
		ws := &coalescingWriteSyncer{sink: testSink{
			write: func(p []byte) (int, error) {
				calls = append(calls, string(p))
				<-release
				return len(p), nil
			},
			sync: func() error {
				calls = append(calls, "sync")
				<-release
				return syncErr
			},
		}}

		first := enqueue(t, ws, "first\n")
		second := enqueue(t, ws, "second\n")
		third := enqueue(t, ws, "third\n")
		barrier := enqueue(t, ws, "")
		fourth := enqueue(t, ws, "fourth\n")
		fifth := enqueue(t, ws, "fifth\n")
		require.Equal(t, []string{"first\n"}, calls)
		release <- struct{}{}
		synctest.Wait()
		assert.Len(t, first, 1)
		require.Empty(t, second)
		require.Empty(t, third)
		require.Empty(t, barrier)
		require.Equal(t, []string{"first\n", "second\nthird\n"}, calls)
		require.Equal(t, "second\nthird\n", string(ws.buf))
		batchStart := &ws.buf[0]
		release <- struct{}{}
		synctest.Wait()
		require.Equal(t, writeResult{n: 6}, <-first)
		require.Equal(t, writeResult{n: 7}, <-second)
		require.Equal(t, writeResult{n: 6}, <-third)
		require.Empty(t, barrier)
		require.Empty(t, fourth)
		require.Equal(t, []string{"first\n", "second\nthird\n", "sync"}, calls)
		close(release)
		require.Equal(t, writeResult{err: syncErr}, <-barrier)
		require.Equal(t, writeResult{n: 7}, <-fourth)
		require.Equal(t, writeResult{n: 6}, <-fifth)
		require.Equal(t, []string{"first\n", "second\nthird\n", "sync", "fourth\nfifth\n"}, calls)
		require.Same(t, batchStart, &ws.buf[0])
	})
}

func TestCoalescingSyncerKeepsOversizedRecordsWhole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var calls []string
		ws := &coalescingWriteSyncer{sink: testSink{write: func(p []byte) (int, error) {
			<-release
			calls = append(calls, string(p))
			return len(p), nil
		}}}
		full := strings.Repeat("x", 65533) + "\n"
		oversized := strings.Repeat("y", 65536) + "\n"
		lines := []string{"start\n", full, "a\n", "b\n", oversized, "c\n"}
		var results []<-chan writeResult
		for _, line := range lines {
			results = append(results, enqueue(t, ws, line))
		}
		close(release)
		for i, done := range results {
			require.Equal(t, writeResult{n: len(lines[i])}, <-done)
		}
		require.Equal(t, []string{"start\n", full + "a\n", "b\n", oversized, "c\n"}, calls)
	})
}

func TestCoalescingSyncerRetriesShortWritesAndReportsTheFailedRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var output bytes.Buffer
		var calls []string
		full := errors.New("disk full")
		ws := &coalescingWriteSyncer{sink: testSink{
			write: func(p []byte) (int, error) {
				<-release
				calls = append(calls, string(p))
				switch len(calls) {
				case 1, 3:
					return output.Write(p[:2])
				case 4, 5:
					if err := output.WriteByte(p[0]); err != nil {
						return 0, err
					}
					return 1, full
				case 6:
					return 0, full
				default:
					return output.Write(p)
				}
			},
			sync: func() error {
				calls = append(calls, "sync")
				return nil
			},
		}}
		first := enqueue(t, ws, "start\n")
		second := enqueue(t, ws, "a\n")
		third := enqueue(t, ws, "beta\n")
		fourth := enqueue(t, ws, "end\n")
		close(release)
		require.Equal(t, writeResult{n: 6}, <-first)
		require.Equal(t, writeResult{n: 2}, <-second)
		require.Equal(t, writeResult{n: 1, err: full}, <-third)
		require.Equal(t, writeResult{err: full}, <-fourth)
		require.Equal(t, "start\na\nb", output.String())

		require.ErrorIs(t, ws.Sync(), full)
		n, err := ws.Write([]byte("rejected\n"))
		require.Equal(t, 0, n)
		require.ErrorIs(t, err, full)
		require.Equal(t, "start\na\nbe", output.String())
		require.NoError(t, ws.Sync())
		n, err = ws.Write([]byte("next\n"))
		require.NoError(t, err)
		require.Equal(t, 5, n)
		require.Equal(t, "start\na\nbeta\nnext\n", output.String())
		require.Equal(t, []string{"start\n", "art\n", "a\nbeta\nend\n", "beta\nend\n", "eta\n", "ta\n", "ta\n", "sync", "next\n"}, calls)
	})
}

func TestCoalescingSyncerDoesNotReplayAWriteMakingZeroProgress(t *testing.T) {
	var calls []string
	ws := &coalescingWriteSyncer{sink: testSink{write: func(p []byte) (int, error) {
		calls = append(calls, string(p))
		if len(calls) == 1 {
			return 0, nil
		}
		return len(p), nil
	}}}
	n, err := ws.Write(nil)
	require.NoError(t, err)
	require.Zero(t, n)
	require.Empty(t, calls)
	p := []byte("one\n")
	n, err = ws.Write(p)
	require.ErrorIs(t, err, io.ErrShortWrite)
	require.Zero(t, n)
	clear(p)
	n, err = ws.Write([]byte("two\n"))
	require.NoError(t, err)
	require.Equal(t, 4, n)
	require.Equal(t, []string{"one\n", "two\n"}, calls)
}

func TestCoalescingSyncerOwnsOnlyTheUnwrittenTailOfAPartialRecord(t *testing.T) {
	failure := errors.New("write failed")
	var calls []string
	ws := &coalescingWriteSyncer{sink: testSink{write: func(p []byte) (int, error) {
		calls = append(calls, string(p))
		switch len(calls) {
		case 1:
			return 1, failure
		case 2:
			return len(p), failure
		}
		return len(p), nil
	}}}
	p := []byte("one\n")
	n, err := ws.Write(p)
	require.Equal(t, 1, n)
	require.ErrorIs(t, err, failure)
	clear(p)
	n, err = ws.Write([]byte("rejected\n"))
	require.Zero(t, n)
	require.ErrorIs(t, err, failure)
	n, err = ws.Write([]byte("two\n"))
	require.Equal(t, 4, n)
	require.NoError(t, err)
	require.Equal(t, []string{"one\n", "ne\n", "two\n"}, calls)
}

func TestCoalescingSyncerHandsOffOversizedRecordsAndDoesNotRetryRejections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		rejected := errors.New("record too large")
		var calls []int
		ws := &coalescingWriteSyncer{sink: testSink{write: func(p []byte) (int, error) {
			<-release
			calls = append(calls, len(p))
			if len(p) > 65536 {
				return 0, rejected
			}
			return len(p), nil
		}}}
		first := enqueue(t, ws, "start\n")
		large := enqueue(t, ws, strings.Repeat("x", 65536)+"\n")
		later := enqueue(t, ws, "next\n")
		release <- struct{}{}
		synctest.Wait()
		require.Len(t, first, 1)
		require.Equal(t, writeResult{n: 6}, <-first)
		require.Empty(t, large)
		close(release)
		require.Equal(t, writeResult{err: rejected}, <-large)
		require.Equal(t, writeResult{n: 5}, <-later)
		require.Equal(t, []int{6, 65537, 5}, calls)
	})
}

func TestCoalescingSyncerPreservesConcurrentWritersInOrder(t *testing.T) {
	const writers, records = 32, 128
	var output bytes.Buffer
	ws := &coalescingWriteSyncer{sink: zapcore.AddSync(&output)}
	var wg sync.WaitGroup
	for id := range writers {
		wg.Go(func() {
			for seq := range records {
				line := fmt.Appendf(nil, "%d/%d\n", id, seq)
				n, err := ws.Write(line)
				if err != nil || n != len(line) {
					t.Errorf("Write(%q) returned %d, %v", line, n, err)
					return
				}
				clear(line)
			}
		})
	}
	wg.Wait()
	require.NoError(t, ws.Sync())
	var next [writers]int
	for line := range strings.SplitAfterSeq(output.String(), "\n") {
		if line == "" {
			continue
		}
		var id int
		_, err := fmt.Sscanf(line, "%d/", &id)
		require.NoError(t, err)
		require.Equal(t, fmt.Sprintf("%d/%d\n", id, next[id]), line)
		next[id]++
	}
	for _, count := range next {
		require.Equal(t, records, count)
	}
}

func TestCoalescingSyncerReleasesTheQueueAfterASinkPanic(t *testing.T) {
	for _, operation := range []string{"write", "sync"} {
		t.Run(operation, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				failure := errors.New("sink panicked")
				var output bytes.Buffer
				var later <-chan writeResult
				ws := &coalescingWriteSyncer{}
				failOnce := func() {
					if later == nil {
						later = enqueue(t, ws, "queued\n")
						panic(failure)
					}
				}
				ws.sink = testSink{
					write: func(p []byte) (int, error) {
						failOnce()
						return output.Write(p)
					},
					sync: func() error {
						failOnce()
						return nil
					},
				}
				require.PanicsWithValue(t, failure, func() {
					if operation == "sync" {
						_ = ws.Sync()
					} else {
						_, _ = ws.Write([]byte("failed\n"))
					}
				})
				require.Equal(t, writeResult{n: 7}, <-later)
				n, err := ws.Write([]byte("next\n"))
				require.NoError(t, err)
				require.Equal(t, 5, n)
				require.NoError(t, ws.Sync())
				require.Equal(t, "queued\nnext\n", output.String())
			})
		})
	}
}

func TestCoalescingSyncerFailsEveryWaitingWriterInAPanickingBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var second, barrier, later <-chan writeResult
		caught := make(chan any, 1)
		var calls []string
		ws := &coalescingWriteSyncer{}
		ws.sink = testSink{
			write: func(p []byte) (int, error) {
				calls = append(calls, string(p))
				switch len(calls) {
				case 1:
					go func() {
						defer func() { caught <- recover() }()
						_, _ = ws.Write([]byte("one\n"))
					}()
					synctest.Wait()
					second = enqueue(t, ws, "two\n")
					barrier = enqueue(t, ws, "")
					later = enqueue(t, ws, "later\n")
				case 2:
					panic("batch failed")
				}
				return len(p), nil
			},
			sync: func() error {
				calls = append(calls, "sync")
				return nil
			},
		}
		n, err := ws.Write([]byte("start\n"))
		require.NoError(t, err)
		require.Equal(t, 6, n)
		require.Equal(t, "batch failed", <-caught)
		got := <-second
		require.Zero(t, got.n)
		require.EqualError(t, got.err, "access log sink panicked")
		require.Equal(t, writeResult{}, <-barrier)
		require.Equal(t, writeResult{n: 6}, <-later)
		require.Equal(t, []string{"start\n", "one\ntwo\n", "sync", "later\n"}, calls)
	})
}

func TestCoalescingSyncerHandsOffAfterAQueuedSyncPanics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var output bytes.Buffer
		ws := &coalescingWriteSyncer{sink: testSink{
			write: func(p []byte) (int, error) {
				<-release
				return output.Write(p)
			},
			sync: func() error { panic("sync failed") },
		}}
		first := enqueue(t, ws, "first\n")
		caught := make(chan any, 1)
		go func() {
			defer func() { caught <- recover() }()
			_ = ws.Sync()
		}()
		synctest.Wait()
		later := enqueue(t, ws, "later\n")
		close(release)
		require.Equal(t, writeResult{n: 6}, <-first)
		require.Equal(t, "sync failed", <-caught)
		require.Equal(t, writeResult{n: 6}, <-later)
		require.Equal(t, "first\nlater\n", output.String())
	})
}

func TestAccessLoggerMatchesUnbufferedOutput(t *testing.T) {
	for _, pretty := range []bool{false, true} {
		t.Run(fmt.Sprintf("pretty=%t", pretty), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var want, got bytes.Buffer
				var writes []string
				release := make(chan struct{})
				sink := testSink{
					write: func(p []byte) (int, error) {
						<-release
						writes = append(writes, string(p))
						return got.Write(p)
					},
					sync: func() error { return nil },
				}
				plain := NewZapLogger(zapcore.AddSync(&want), pretty, false, false, zap.InfoLevel)
				logger := NewZapAccessLogger(sink, zap.InfoLevel, false, pretty, false)
				emit := func(log *zap.Logger, i int) {
					log.With(zap.String("log_type", "request")).Info("/graphql",
						zap.Int("status", 200), zap.Int("id", i), zap.String("query", "x=一\n\"two\""),
						zap.Duration("latency", 42*time.Millisecond))
				}
				var lines []string
				for i := range 3 {
					start := want.Len()
					emit(plain, i)
					lines = append(lines, want.String()[start:])
					go emit(logger, i)
					synctest.Wait()
				}
				close(release)
				synctest.Wait()
				require.Equal(t, want.Bytes(), got.Bytes())
				require.Equal(t, []string{lines[0], lines[1] + lines[2]}, writes)
				require.NoError(t, logger.Sync())
			})
		})
	}
}

func TestBufferedAccessLoggerFlushesOnClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	f, err := NewLogFile(path, 0)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, f.Close()) })
	logger, err := NewJSONZapBufferedLogger(BufferedLoggerOptions{WS: f, BufferSize: 4096, FlushInterval: time.Hour})
	require.NoError(t, err)
	entry := zapcore.Entry{Time: time.Unix(12, 0), Message: "/graphql"}
	require.NoError(t, logger.Logger.Core().Write(entry, nil))
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Empty(t, before)
	require.NoError(t, logger.Close())
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	var want bytes.Buffer
	require.NoError(t, NewZapLogger(zapcore.AddSync(&want), false, false, false, zap.InfoLevel).Core().Write(entry, nil))
	require.Equal(t, want.Bytes(), after)
}

type exitClock struct{ zapcore.Clock }

func (exitClock) Now() time.Time { return time.Unix(12, 0) }

func TestAccessLoggerProcessExit(t *testing.T) {
	if mode := os.Getenv("TEST_ACCESS_LOG_EXIT"); mode != "" {
		sink := testSink{
			write: func(p []byte) (int, error) { return os.Stdout.Write(p[:min(len(p), 5)]) },
			sync:  func() error { _, err := os.Stdout.WriteString("sync\n"); return err },
		}
		logger := NewZapAccessLogger(sink, zap.InfoLevel, false, false, false)
		logger = logger.WithOptions(zap.WithClock(exitClock{zapcore.DefaultClock}))
		logger.Info("/graphql")
		if mode == "fatal" {
			logger.Fatal("shutdown")
		}
		os.Exit(0)
	}
	for _, mode := range []string{"normal", "fatal"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAccessLoggerProcessExit$")
			cmd.Env = append(os.Environ(), "TEST_ACCESS_LOG_EXIT="+mode)
			output, err := cmd.Output()
			if mode == "fatal" {
				exit, ok := errors.AsType[*exec.ExitError](err)
				require.True(t, ok)
				require.Equal(t, 1, exit.ExitCode())
			} else {
				require.NoError(t, err)
			}
			host, err := os.Hostname()
			require.NoError(t, err)
			want := fmt.Sprintf(`{"level":"info","time":12000,"msg":"/graphql","hostname":%q,"pid":%d}`+"\n", host, cmd.Process.Pid)
			if mode == "fatal" {
				want += fmt.Sprintf(`{"level":"fatal","time":12000,"msg":"shutdown","hostname":%q,"pid":%d}`+"\nsync\n", host, cmd.Process.Pid)
			}
			require.Equal(t, want, string(output))
		})
	}
}

func TestCoalescingSyncerDoesNotWaitForWritesAfterSync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var calls []string
		ws := &coalescingWriteSyncer{sink: testSink{
			write: func(p []byte) (int, error) {
				calls = append(calls, string(p))
				<-release
				return len(p), nil
			},
			sync: func() error {
				calls = append(calls, "sync")
				<-release
				return nil
			},
		}}
		first := enqueue(t, ws, "one\n")
		barrier := enqueue(t, ws, "")
		second := enqueue(t, ws, "two\n")
		release <- struct{}{}
		synctest.Wait()
		require.Equal(t, writeResult{n: 4}, <-first)
		require.Equal(t, []string{"one\n", "sync"}, calls)
		release <- struct{}{}
		synctest.Wait()
		require.Equal(t, writeResult{}, <-barrier)
		require.Equal(t, []string{"one\n", "sync", "two\n"}, calls)
		release <- struct{}{}
		require.Equal(t, writeResult{n: 4}, <-second)

		barrier = enqueue(t, ws, "")
		third := enqueue(t, ws, "three\n")
		release <- struct{}{}
		synctest.Wait()
		require.Equal(t, writeResult{}, <-barrier)
		require.Equal(t, []string{"one\n", "sync", "two\n", "sync", "three\n"}, calls)
		close(release)
		require.Equal(t, writeResult{n: 6}, <-third)
	})
}

func TestCoalescingSyncerDoesNotFailCompletedRecordsAtAnErrorBoundary(t *testing.T) {
	for _, written := range []int{0, 4} {
		t.Run(fmt.Sprintf("bytes written in final record=%d", written), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				failure := errors.New("write failed")
				var calls []string
				ws := &coalescingWriteSyncer{sink: testSink{
					write: func(p []byte) (int, error) {
						<-release
						calls = append(calls, string(p))
						switch len(calls) {
						case 2:
							return 4, nil
						case 3:
							return written, failure
						}
						return len(p), nil
					},
					sync: func() error {
						calls = append(calls, "sync")
						return nil
					},
				}}
				start := enqueue(t, ws, "start\n")
				first := enqueue(t, ws, "one\n")
				second := enqueue(t, ws, "two\n")
				close(release)
				require.Equal(t, writeResult{n: 6}, <-start)
				require.Equal(t, writeResult{n: 4}, <-first)
				require.Equal(t, writeResult{n: written, err: failure}, <-second)
				require.Nil(t, ws.remainder)
				require.NoError(t, ws.Sync())
				require.Equal(t, []string{"start\n", "one\ntwo\n", "two\n", "sync"}, calls)
			})
		})
	}
}
