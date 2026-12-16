package core

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/internal/requestlogger"
	"github.com/wundergraph/cosmo/router/pkg/logging"
	"go.uber.org/zap"
)

type accessLogFile struct {
	*os.File
	writes atomic.Int64
}

func (f *accessLogFile) Write(p []byte) (int, error) {
	f.writes.Add(1)
	return f.File.Write(p)
}

func benchmarkAccessLogger(b *testing.B) (*accessLogFile, func(http.Handler) http.Handler) {
	file, err := logging.NewLogFile(filepath.Join(b.TempDir(), "access.log"), 0)
	require.NoError(b, err)
	b.Cleanup(func() { require.NoError(b, file.Close()) })
	sink := &accessLogFile{File: file}
	logger := logging.NewZapAccessLogger(sink, zap.InfoLevel, false, false, false)
	logRequest := requestlogger.New(logger,
		requestlogger.WithDefaultOptions(),
		requestlogger.WithNoTimeField(),
		requestlogger.WithFields(zap.String("config_version", "2026-01-01")),
		requestlogger.WithLogLevelHandler(LogLevelHandler),
		requestlogger.WithFieldsHandler(RouterAccessLogsFieldHandler),
	)
	return sink, func(next http.Handler) http.Handler { return middleware.RequestID(logRequest(next)) }
}

func BenchmarkAccessLog(b *testing.B) {
	for _, name := range []string{"Serial", "Parallel"} {
		b.Run(name, func(b *testing.B) {
			sink, middleware := benchmarkAccessLogger(b)
			handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			request := httptest.NewRequest(http.MethodPost, "/graphql", nil)
			request.Header.Set("User-Agent", "Go-http-client/1.1")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			sink.writes.Store(0)
			b.ReportAllocs()
			b.ResetTimer()
			if name == "Serial" {
				for b.Loop() {
					handler.ServeHTTP(response, request)
				}
			} else {
				b.SetParallelism(8)
				b.RunParallel(func(pb *testing.PB) {
					w := httptest.NewRecorder()
					for pb.Next() {
						handler.ServeHTTP(w, request)
					}
				})
				b.StopTimer()
			}
			b.ReportMetric(float64(sink.writes.Load())/float64(b.N), "writes/op")
		})
	}
}
