package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/logging"
	"go.uber.org/goleak"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func accessLogResources(path string, buffered bool) RouterResources {
	return RouterResources{
		Logger: zap.NewNop(),
		Config: &config.Config{
			JSONLog:       true,
			ShutdownDelay: time.Second,
			AccessLogs: config.AccessLogsConfig{
				Enabled: true,
				Level:   "warn",
				Output: config.AccessLogsOutputConfig{
					Stdout: config.AccessLogsStdOutOutputConfig{Enabled: true},
					File:   config.AccessLogsFileOutputConfig{Enabled: path != "", Path: path, Mode: 0600},
				},
				Buffer: config.AccessLogsBufferConfig{Enabled: buffered, Size: 4096, FlushInterval: time.Hour},
			},
		},
	}
}

func accessLogEntry(t *testing.T, logger *zap.Logger) []byte {
	t.Helper()
	entry := zapcore.Entry{Time: time.Unix(12, 0), Level: zap.WarnLevel, Message: "/graphql"}
	var want bytes.Buffer
	plain := logging.NewZapLogger(zapcore.AddSync(&want), false, false, false, zap.WarnLevel)
	require.NoError(t, plain.Core().Write(entry, nil))
	require.False(t, logger.Core().Enabled(zap.InfoLevel))
	require.True(t, logger.Core().Enabled(zap.WarnLevel))
	require.NoError(t, logger.Core().Write(entry, nil))
	return want.Bytes()
}

func TestAccessLogFileShutdown(t *testing.T) {
	for _, buffered := range []bool{false, true} {
		t.Run(fmt.Sprintf("buffered=%t", buffered), func(t *testing.T) {
			defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
			path := filepath.Join(t.TempDir(), "access.log")
			r, err := newRouter(t.Context(), accessLogResources(path, buffered))
			require.NoError(t, err)
			r.usage = &UsageTrackerNoOp{}
			logger := r.accessLogsConfig.Logger
			want := accessLogEntry(t, logger)
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			if buffered {
				require.Empty(t, before)
			} else {
				require.Equal(t, want, before)
			}
			require.NoError(t, r.Shutdown(t.Context()))
			require.NoError(t, r.Shutdown(t.Context()))
			got, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, want, got)
			info, err := os.Stat(path)
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0600), info.Mode().Perm())
			require.ErrorIs(t, logger.Sync(), os.ErrClosed)
		})
	}
}

func TestAccessLogStdoutShutdown(t *testing.T) {
	for _, buffered := range []bool{false, true} {
		t.Run(fmt.Sprintf("buffered=%t", buffered), func(t *testing.T) {
			defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
			reader, writer, err := os.Pipe()
			require.NoError(t, err)
			defer func() { require.NoError(t, reader.Close()) }()
			stdout := os.Stdout
			os.Stdout = writer
			defer func() { os.Stdout = stdout }()
			r, err := newRouter(t.Context(), accessLogResources("", buffered))
			require.NoError(t, err)
			r.usage = &UsageTrackerNoOp{}
			want := accessLogEntry(t, r.accessLogsConfig.Logger)
			require.NoError(t, r.Shutdown(t.Context()))
			_, err = writer.WriteString("next\n")
			require.NoError(t, err)
			require.NoError(t, writer.Close())
			// Even a closed stream must not receive an fsync.
			require.NoError(t, r.accessLogsConfig.Logger.Sync())
			got, err := io.ReadAll(reader)
			require.NoError(t, err)
			require.Equal(t, append(want, "next\n"...), got)
		})
	}
}

func TestAccessLogCreationFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "access.log")
	r, err := newRouter(t.Context(), accessLogResources(path, false))
	require.Nil(t, r)
	require.ErrorIs(t, err, os.ErrNotExist)
	var pathErr *os.PathError
	require.ErrorAs(t, err, &pathErr)
	require.Equal(t, path, pathErr.Path)
	require.EqualError(t, err, "could not create log file: "+pathErr.Error())
}

func TestAccessLogCleanupOnRouterError(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	path := filepath.Join(t.TempDir(), "access.log")
	params := accessLogResources(path, false)
	params.Config.CORS.Enabled = true
	var partial *Router
	r, err := newRouter(t.Context(), params, func(r *Router) { partial = r })
	require.Nil(t, r)
	require.EqualError(t, err, "invalid CORS configuration: conflict settings: all origins disabled")
	require.NotNil(t, partial)
	require.ErrorIs(t, partial.accessLogsConfig.Logger.Sync(), os.ErrClosed)
}

func TestAccessLogCleanupOnStartError(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	params := accessLogResources(filepath.Join(t.TempDir(), "access.log"), false)
	params.Config.StorageProviders.S3 = []config.S3StorageProvider{{ID: "test"}, {ID: "test"}}
	rs, err := NewRouterSupervisor(&RouterSupervisorOpts{
		BaseLogger:    params.Logger,
		ConfigFactory: func() (*config.Config, error) { return params.Config, nil },
	})
	require.NoError(t, err)
	err = rs.Start()
	require.EqualError(t, err, "router start error: failed to start router: failed to bootstrap router: duplicate s3 storage provider with id 'test'")
	require.ErrorIs(t, rs.router.accessLogsConfig.Logger.Sync(), os.ErrClosed)
	require.ErrorIs(t, rs.routerCtx.Err(), context.Canceled)
}

type cleanupLog struct {
	logger  *zap.Logger
	release chan struct{}
}

func (c cleanupLog) Module() ModuleInfo { return ModuleInfo{ID: "cleanup"} }

func (c cleanupLog) Cleanup() error {
	<-c.release
	return c.logger.Core().Write(zapcore.Entry{Message: "last"}, nil)
}

type shutdownSink struct {
	bytes.Buffer
	synced  chan string
	release chan struct{}
	err     error
}

func (s *shutdownSink) Sync() error {
	s.synced <- s.String()
	<-s.release
	return s.err
}

type shutdownUsage struct {
	UsageTrackerNoOp
	closed bool
}

func (u *shutdownUsage) Close() { u.closed = true }

func TestShutdownWaitsForFinalAccessLog(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	synctest.Test(t, func(t *testing.T) {
		sink := &shutdownSink{synced: make(chan string, 1), release: make(chan struct{}), err: errors.New("sync failed")}
		logger := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zapcore.EncoderConfig{MessageKey: "msg"}), sink, zap.InfoLevel))
		r, err := NewRouter(t.Context(), WithAccessLogs(&AccessLogsConfig{Logger: logger}))
		require.NoError(t, err)
		usage := &shutdownUsage{}
		r.usage = usage
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		params := accessLogResources("", false)
		rs := &RouterSupervisor{router: r, logger: params.Logger, routerCancel: cancel, resources: &params}
		cleaner := cleanupLog{logger: logger, release: make(chan struct{})}
		r.modules = []Module{cleaner}
		done := make(chan error, 1)
		go func() { done <- rs.stopRouter(true) }()
		synctest.Wait()
		assert.Empty(t, sink.synced)
		close(cleaner.release)
		synctest.Wait()
		assert.Empty(t, done)
		assert.Len(t, sink.synced, 1)
		assert.NoError(t, ctx.Err())
		close(sink.release)
		require.ErrorIs(t, <-done, sink.err)
		require.Equal(t, "{\"msg\":\"last\"}\n", <-sink.synced)
		require.True(t, usage.closed)
		require.ErrorIs(t, ctx.Err(), context.Canceled)
		require.NoError(t, r.Shutdown(t.Context()))
		require.Empty(t, sink.synced)
	})
}

type shortLogSink struct {
	bytes.Buffer
	calls      int
	failure    error
	persistent bool
}

func (s *shortLogSink) Write(p []byte) (int, error) {
	s.calls++
	if s.calls == 1 {
		s.Buffer.Write(p[:3])
		return 3, s.failure
	}
	if s.persistent {
		return 0, s.failure
	}
	return s.Buffer.Write(p)
}

func TestAccessLogFailureOnReloadPreservesModuleError(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	sink := &shortLogSink{failure: errors.New("write failed"), persistent: true}
	logger := logging.NewZapAccessLogger(zapcore.AddSync(sink), zap.InfoLevel, false, false, false)
	r, err := NewRouter(t.Context(), WithAccessLogs(&AccessLogsConfig{Logger: logger}))
	require.NoError(t, err)
	r.usage = &UsageTrackerNoOp{}
	cleaner := cleanupLog{logger: logger, release: make(chan struct{})}
	close(cleaner.release)
	r.modules = []Module{cleaner}
	params := accessLogResources("", false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rs := &RouterSupervisor{router: r, logger: params.Logger, routerCancel: cancel, resources: &params}
	err = rs.stopRouter(false)
	require.ErrorIs(t, err, sink.failure)
	require.EqualError(t, err, "failed to shutdown router gracefully: failed to clean module cleanup: write failed")
	require.Equal(t, 2, sink.calls)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
}

func TestShutdownAfterPartialAccessLogWrite(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		t.Run(fmt.Sprintf("persistent=%t", persistent), func(t *testing.T) {
			sink := &shortLogSink{failure: errors.New("write failed"), persistent: persistent}
			logger := logging.NewZapAccessLogger(zapcore.AddSync(sink), zap.InfoLevel, false, false, false)
			r, err := NewRouter(t.Context(), WithAccessLogs(&AccessLogsConfig{Logger: logger}))
			require.NoError(t, err)
			r.usage = &UsageTrackerNoOp{}
			entry := zapcore.Entry{Time: time.Unix(12, 0), Message: "last"}
			require.ErrorIs(t, logger.Core().Write(entry, nil), sink.failure)
			require.Equal(t, `{"l`, sink.String())
			err = r.Shutdown(t.Context())
			if persistent {
				require.ErrorIs(t, err, sink.failure)
				require.Equal(t, `{"l`, sink.String())
			} else {
				require.NoError(t, err)
				var want bytes.Buffer
				plain := logging.NewZapLogger(zapcore.AddSync(&want), false, false, false, zap.InfoLevel)
				require.NoError(t, plain.Core().Write(entry, nil))
				require.Equal(t, want.String(), sink.String())
			}
			require.Equal(t, 2, sink.calls)
		})
	}
}

func TestConfiguredAccessLogBuffer(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	path := filepath.Join(t.TempDir(), "access.log")
	params := accessLogResources(path, true)
	var encoded bytes.Buffer
	entry := zapcore.Entry{Time: time.Unix(12, 0), Level: zap.WarnLevel, Message: "/graphql"}
	require.NoError(t, logging.NewZapLogger(zapcore.AddSync(&encoded), false, false, false, zap.WarnLevel).Core().Write(entry, nil))
	params.Config.AccessLogs.Buffer.Size = config.BytesString(encoded.Len())
	r, err := newRouter(t.Context(), params)
	require.NoError(t, err)
	r.usage = &UsageTrackerNoOp{}
	core := r.accessLogsConfig.Logger.Core()
	require.NoError(t, core.Write(entry, nil))
	require.NoError(t, core.Write(entry, nil))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, encoded.Bytes(), data)
	require.NoError(t, r.Shutdown(t.Context()))
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, bytes.Repeat(encoded.Bytes(), 2), data)
}

func TestAccessLogSyncErrors(t *testing.T) {
	stderr := &os.PathError{Op: "sync", Path: os.Stderr.Name(), Err: errors.New("sync failed")}
	stdout := &os.PathError{Op: "write", Path: os.Stdout.Name(), Err: io.ErrShortWrite}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"caller sync", stderr},
		{"write error", stdout},
		{"closed file", &os.PathError{Op: "sync", Path: "access.log", Err: os.ErrClosed}},
		{"wrapped", fmt.Errorf("sync: %w", stderr)},
		{"joined", errors.Join(stderr, stdout)},
		{"nested failure", fmt.Errorf("flush: %w", errors.Join(stderr, io.ErrShortWrite))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &shutdownSink{synced: make(chan string, 1), release: make(chan struct{}), err: tc.err}
			close(sink.release)
			logger := logging.NewZapAccessLogger(sink, zap.InfoLevel, false, false, false)
			r, err := NewRouter(t.Context(), WithAccessLogs(&AccessLogsConfig{Logger: logger}))
			require.NoError(t, err)
			r.usage = &UsageTrackerNoOp{}
			err = r.Shutdown(t.Context())
			require.Len(t, sink.synced, 1)
			require.ErrorIs(t, err, tc.err)
			require.EqualError(t, err, "failed to flush access logs: "+tc.err.Error())
		})
	}
}

func TestAccessLogCallerOwnsFile(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	path := filepath.Join(t.TempDir(), "caller.log")
	f, err := logging.NewLogFile(path, 0600)
	require.NoError(t, err)
	defer func() { require.NoError(t, f.Close()) }()
	sink := &zapcore.BufferedWriteSyncer{WS: f, FlushInterval: time.Hour}
	defer func() { require.NoError(t, sink.Stop()) }()
	logger := logging.NewZapAccessLogger(sink, zap.WarnLevel, false, false, false)
	r, err := NewRouter(t.Context(), WithAccessLogs(&AccessLogsConfig{Logger: logger}))
	require.NoError(t, err)
	r.usage = &UsageTrackerNoOp{}
	want := accessLogEntry(t, logger)
	require.NoError(t, r.Shutdown(t.Context()))
	_, err = f.WriteString("next\n")
	require.NoError(t, err)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, append(want, "next\n"...), got)
}

func TestAccessLogClosesFileAfterFlushError(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires /dev/full")
	}
	for _, buffered := range []bool{false, true} {
		t.Run(fmt.Sprintf("buffered=%t", buffered), func(t *testing.T) {
			defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
			var mainLog, errorOutput bytes.Buffer
			params := accessLogResources("/dev/full", buffered)
			params.Logger = logging.NewZapLogger(zapcore.AddSync(&mainLog), false, false, false, zap.ErrorLevel)
			r, err := newRouter(t.Context(), params)
			require.NoError(t, err)
			r.usage = &UsageTrackerNoOp{}
			logger := r.accessLogsConfig.Logger.WithOptions(zap.ErrorOutput(zapcore.AddSync(&errorOutput)))
			var pathErr *os.PathError
			if buffered {
				accessLogEntry(t, logger)
				require.ErrorAs(t, r.Shutdown(t.Context()), &pathErr)
				require.Equal(t, "write", pathErr.Op)
				require.Equal(t, "/dev/full", pathErr.Path)
			} else {
				// Unbuffered write errors go straight to zap's error output.
				writeErr := logger.Core().Write(zapcore.Entry{Level: zap.WarnLevel, Message: "/graphql"}, nil)
				require.Error(t, writeErr)
				var want bytes.Buffer
				for range 2 {
					entry := logger.Check(zap.WarnLevel, "/graphql")
					require.NotNil(t, entry)
					fmt.Fprintf(&want, "%v write error: %v\n", entry.Time, writeErr)
					entry.Write()
					require.Equal(t, want.String(), errorOutput.String())
				}
				// The device has no fsync, and there is nothing left to flush.
				require.NoError(t, r.Shutdown(t.Context()))
			}
			require.Empty(t, mainLog.String())
			require.ErrorIs(t, logger.Sync(), os.ErrClosed)
		})
	}
}

func TestAccessLogShutdownWithExpiredContext(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	sink := &shutdownSink{synced: make(chan string, 1), release: make(chan struct{})}
	close(sink.release)
	logger := logging.NewZapAccessLogger(sink, zap.WarnLevel, false, false, false)
	r, err := NewRouter(t.Context(), WithAccessLogs(&AccessLogsConfig{Logger: logger}))
	require.NoError(t, err)
	r.usage = &UsageTrackerNoOp{}
	want := accessLogEntry(t, logger)
	ctx, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
	require.NoError(t, r.Shutdown(ctx))
	require.Len(t, sink.synced, 1)
	require.Equal(t, string(want), <-sink.synced)
}

func TestAccessLogShutdownDeadline(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	for _, delay := range []time.Duration{0, time.Second} {
		t.Run(delay.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sink := &shutdownSink{synced: make(chan string, 1), release: make(chan struct{})}
				defer close(sink.release)
				logger := logging.NewZapAccessLogger(sink, zap.InfoLevel, false, false, false)
				r, err := NewRouter(t.Context(), WithAccessLogs(&AccessLogsConfig{Logger: logger}))
				require.NoError(t, err)
				r.usage = &UsageTrackerNoOp{}
				ctx, cancel := context.WithTimeout(t.Context(), delay)
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- r.Shutdown(ctx) }()
				synctest.Wait()
				require.Len(t, sink.synced, 1)
				require.Empty(t, done)
				time.Sleep(max(delay, 10*time.Millisecond))
				synctest.Wait()
				require.Len(t, done, 1)
				err = <-done
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.EqualError(t, err, "failed to flush access logs: context deadline exceeded")
				require.NoError(t, r.Shutdown(t.Context()))
			})
		})
	}
}

type panickingSyncer struct{ bytes.Buffer }

func (*panickingSyncer) Sync() error { panic("broken sink") }

func TestAccessLogSyncPanic(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	logger := logging.NewZapAccessLogger(&panickingSyncer{}, zap.InfoLevel, false, false, false)
	r, err := NewRouter(t.Context(), WithAccessLogs(&AccessLogsConfig{Logger: logger}))
	require.NoError(t, err)
	r.usage = &UsageTrackerNoOp{}
	require.EqualError(t, r.Shutdown(t.Context()), "failed to flush access logs: access log sink panicked: broken sink")
}

func TestAccessLogStandardStreamTee(t *testing.T) {
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	defer func() { require.NoError(t, reader.Close()) }()
	stderr := os.Stderr
	os.Stderr = writer
	defer func() { os.Stderr = stderr }()
	sink := &shutdownSink{
		synced:  make(chan string, 1),
		release: make(chan struct{}),
	}
	close(sink.release)
	stream := logging.NewZapLogger(os.Stderr, false, false, false, zap.InfoLevel)
	logger := zap.New(zapcore.NewTee(
		stream.Core(),
		zapcore.NewCore(logging.ZapJsonEncoder(), sink, zap.InfoLevel),
	))
	r, err := NewRouter(t.Context(), WithAccessLogs(&AccessLogsConfig{Logger: logger}))
	require.NoError(t, err)
	r.usage = &UsageTrackerNoOp{}
	require.NoError(t, r.Shutdown(t.Context()))
	require.Len(t, sink.synced, 1)
	_, err = writer.WriteString("next\n")
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	require.NoError(t, stream.Sync())
	got, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.Equal(t, "next\n", string(got))
}

func TestAccessLogShutdownWithoutLogger(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			params := accessLogResources("", false)
			params.Config.AccessLogs.Enabled = enabled
			params.Config.AccessLogs.Output.Stdout.Enabled = false
			r, err := newRouter(t.Context(), params)
			require.NoError(t, err)
			r.usage = &UsageTrackerNoOp{}
			if enabled {
				require.NotNil(t, r.accessLogsConfig)
				require.Nil(t, r.accessLogsConfig.Logger)
			} else {
				require.Nil(t, r.accessLogsConfig)
			}
			require.NoError(t, r.Shutdown(t.Context()))
		})
	}
}

func TestAccessLogOnAPipeShutsDownWithoutAnError(t *testing.T) {
	for _, name := range []string{"logger of the caller", "file", "buffered file"} {
		t.Run(name, func(t *testing.T) {
			reader, writer, err := os.Pipe()
			require.NoError(t, err)
			defer func() { require.NoError(t, reader.Close()) }()
			r := &Router{usage: &UsageTrackerNoOp{}}
			if name == "logger of the caller" {
				core := zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), writer, zap.WarnLevel)
				r.accessLogsConfig = &AccessLogsConfig{Logger: zap.New(core)}
			} else {
				path := fmt.Sprintf("/dev/fd/%d", writer.Fd())
				r, err = newRouter(t.Context(), accessLogResources(path, name == "buffered file"))
				require.NoError(t, err)
				r.usage = &UsageTrackerNoOp{}
			}
			var pathErr *os.PathError
			require.ErrorAs(t, writer.Sync(), &pathErr)
			r.accessLogsConfig.Logger.Warn("last record")
			require.NoError(t, r.Shutdown(t.Context()))
			require.NoError(t, writer.Close())
			got, err := io.ReadAll(reader)
			require.NoError(t, err)
			require.Equal(t, 1, bytes.Count(got, []byte("last record")))
		})
	}
}
