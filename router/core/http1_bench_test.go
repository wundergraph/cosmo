package core

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/health"
	"go.uber.org/zap"
)

func BenchmarkHTTP1Listener(b *testing.B) {
	const prefix = "POST /graphql HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\n"
	const body = `{"query":"{a}"}`
	fixed := fmt.Sprintf("%sContent-Length: %d\r\n\r\n%s", prefix, len(body), body)
	chunked := fmt.Sprintf("%sTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n\r\n", prefix, len(body), body)
	for _, tc := range []struct {
		name    string
		wire    string
		clients int
	}{
		{"Serial", fixed, 1},
		{"Concurrent32", fixed, 32},
		{"ChunkedFallback", chunked, 1},
	} {
		b.Run(tc.name, func(b *testing.B) {
			logger := zap.NewNop()
			srv, err := newServer(&httpServerOptions{
				addr: "127.0.0.1:0", logger: logger, healthcheck: health.New(&health.Options{Logger: logger}),
				healthCheckPath: "/health", livenessCheckPath: "/live", readinessCheckPath: "/ready",
			})
			require.NoError(b, err)
			mux := chi.NewRouter()
			reply := []byte(`{"data":{"a":1}}`)
			mux.Post("/graphql", func(w http.ResponseWriter, r *http.Request) {
				if n, err := io.Copy(io.Discard, r.Body); err != nil || n != int64(len(body)) {
					b.Errorf("read %d bytes, error %v", n, err)
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", "16")
				if _, err := w.Write(reply); err != nil {
					b.Error(err)
				}
			})
			srv.state.Store(&serverState{mux: mux})
			done := make(chan error, 1)
			go func() { done <- srv.listenAndServe() }()
			b.Cleanup(func() {
				require.NoError(b, srv.Shutdown(context.Background()))
				require.NoError(b, <-done)
			})

			request := []byte(tc.wire)
			var clients []func() error
			for range tc.clients {
				c, err := net.DialTimeout("tcp", srv.listener.Addr().String(), 5*time.Second)
				require.NoError(b, err)
				b.Cleanup(func() { require.NoError(b, c.Close()) })
				br := bufio.NewReader(c)
				call := func() error {
					if _, err := c.Write(request); err != nil {
						return err
					}
					resp, err := http.ReadResponse(br, nil)
					if err != nil {
						return err
					}
					defer resp.Body.Close()
					n, err := io.Copy(io.Discard, resp.Body)
					if err != nil || resp.StatusCode != http.StatusOK || resp.Close || n != int64(len(reply)) {
						return fmt.Errorf("status %d, close %t, bytes %d, read error %v", resp.StatusCode, resp.Close, n, err)
					}
					return nil
				}
				require.NoError(b, call())
				clients = append(clients, call)
			}
			b.ReportAllocs()
			if tc.clients == 1 {
				for b.Loop() {
					if err := clients[0](); err != nil {
						b.Fatal(err)
					}
				}
				return
			}

			// Each worker has its own warmed socket. One iteration dispatches one
			// request, with at most one outstanding request per client.
			jobs := make(chan struct{})
			var workers sync.WaitGroup
			for _, call := range clients {
				workers.Go(func() {
					for range jobs {
						if err := call(); err != nil {
							b.Error(err)
						}
					}
				})
			}
			b.ResetTimer()
			for range b.N {
				jobs <- struct{}{}
			}
			close(jobs)
			workers.Wait()
			b.StopTimer()
		})
	}
}
