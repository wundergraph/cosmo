package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/internal/circuit"
	"github.com/wundergraph/cosmo/router/internal/retrytransport"
	rmetric "github.com/wundergraph/cosmo/router/pkg/metric"
	"go.uber.org/zap"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestCustomTransportWithRetryCanceledDuringBackoff(t *testing.T) {
	t.Run("pass-through post handler does not expose drained response", func(t *testing.T) {
		attemptCount := 0
		ctx, cancel := context.WithCancel(context.Background())

		baseTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			attemptCount++
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Body:       io.NopCloser(strings.NewReader("upstream error")),
			}, nil
		})

		ct := NewCustomTransport(
			baseTransport,
			retrytransport.RetryOptions{
				Enabled:       true,
				MaxRetryCount: 3,
				Interval:      10 * time.Second,
				MaxDuration:   10 * time.Second,
				ShouldRetry: func(err error, req *http.Request, resp *http.Response) bool {
					return err != nil || (resp != nil && resp.StatusCode >= 500)
				},
				OnRetry: func(count int, req *http.Request, resp *http.Response, sleepDuration time.Duration, err error) {
					go func() {
						time.Sleep(10 * time.Millisecond)
						cancel()
					}()
				},
			},
			rmetric.NewNoopMetrics(),
			nil,
			&circuit.Manager{},
			false,
		)

		headerProp := &HeaderPropagation{}
		ct.postHandlers = []TransportPostHandler{headerProp.OnOriginResponse}

		req := httptest.NewRequest(http.MethodGet, "http://localhost:3000/graphql", nil)
		reqCtx := &requestContext{
			logger:           zap.NewNop(),
			keys:             map[string]any{},
			request:          req,
			telemetry:        &requestTelemetryAttributes{},
			subgraphResolver: &SubgraphResolver{},
		}
		req = req.WithContext(withRequestContext(ctx, reqCtx))

		resp, err := ct.RoundTrip(req)
		require.ErrorIs(t, err, context.Canceled)
		assert.Nil(t, resp)
		assert.Equal(t, 1, attemptCount)
	})

	t.Run("custom post handler can still return intentional fallback response on cancellation", func(t *testing.T) {
		attemptCount := 0
		ctx, cancel := context.WithCancel(context.Background())

		baseTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			attemptCount++
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Body:       io.NopCloser(strings.NewReader("upstream error")),
			}, nil
		})

		ct := NewCustomTransport(
			baseTransport,
			retrytransport.RetryOptions{
				Enabled:       true,
				MaxRetryCount: 3,
				Interval:      10 * time.Second,
				MaxDuration:   10 * time.Second,
				ShouldRetry: func(err error, req *http.Request, resp *http.Response) bool {
					return err != nil || (resp != nil && resp.StatusCode >= 500)
				},
				OnRetry: func(count int, req *http.Request, resp *http.Response, sleepDuration time.Duration, err error) {
					go func() {
						time.Sleep(10 * time.Millisecond)
						cancel()
					}()
				},
			},
			rmetric.NewNoopMetrics(),
			nil,
			&circuit.Manager{},
			false,
		)

		ct.postHandlers = []TransportPostHandler{
			func(resp *http.Response, reqCtx RequestContext) *http.Response {
				assert.Nil(t, resp)
				if se, ok := reqCtx.(interface{ SendError() error }); ok && errors.Is(se.SendError(), context.Canceled) {
					return &http.Response{
						StatusCode: http.StatusServiceUnavailable,
						Body:       io.NopCloser(strings.NewReader("fallback")),
					}
				}
				return nil
			},
		}

		req := httptest.NewRequest(http.MethodGet, "http://localhost:3000/graphql", nil)
		reqCtx := &requestContext{
			logger:           zap.NewNop(),
			keys:             map[string]any{},
			request:          req,
			telemetry:        &requestTelemetryAttributes{},
			subgraphResolver: &SubgraphResolver{},
		}
		req = req.WithContext(withRequestContext(ctx, reqCtx))

		resp, err := ct.RoundTrip(req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
		assert.Equal(t, 1, attemptCount)
	})
}
