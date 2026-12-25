package retrytransport

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/cloudflare/backoff"
	"go.uber.org/zap"
)

type ShouldRetryFunc func(err error, req *http.Request, resp *http.Response) bool
type OnRetryFunc func(count int, req *http.Request, resp *http.Response, sleepDuration time.Duration, err error)

type RetryOptions struct {
	Enabled       bool
	Algorithm     string
	MaxRetryCount int
	Interval      time.Duration
	MaxDuration   time.Duration
	Expression    string
	ShouldRetry   ShouldRetryFunc

	// Test specific only
	OnRetry OnRetryFunc
}

type requestLoggerGetter func(req *http.Request) *zap.Logger

type RetryHTTPTransport struct {
	RoundTripper     http.RoundTripper
	RetryOptions     RetryOptions
	getRequestLogger requestLoggerGetter
}

// parseRetryAfterHeader parses the Retry-After header value according to RFC 7231.
// It supports both delay-seconds and HTTP-date formats.
// Returns the duration to wait before retrying, or 0 if parsing fails.
func parseRetryAfterHeader(logger *zap.Logger, retryAfter string) time.Duration {
	if retryAfter == "" {
		return 0
	}

	var errJoin error

	seconds, err := strconv.Atoi(retryAfter)
	if err != nil {
		errJoin = errors.Join(errJoin, err)
	} else {
		if seconds >= 0 {
			return time.Duration(seconds) * time.Second
		}
	}

	t, err := http.ParseTime(retryAfter)
	if err != nil {
		errJoin = errors.Join(errJoin, err)
	} else {
		if duration := time.Until(t); duration > 0 {
			return duration
		}
	}

	// Collect and print the error in case of a malformed header
	if errJoin != nil {
		logger.Error("Failed to parse Retry-After header", zap.String("retry-after", retryAfter), zap.Error(errJoin))
	}

	return 0
}

// shouldUseRetryAfter determines if we should use Retry-After header for 429 responses
func shouldUseRetryAfter(logger *zap.Logger, resp *http.Response, maxDuration time.Duration) (time.Duration, bool) {
	if resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		return 0, false
	}

	retryAfter := resp.Header.Get("Retry-After")
	if retryAfter == "" {
		return 0, false
	}

	duration := min(parseRetryAfterHeader(logger, retryAfter), maxDuration)

	return duration, duration > 0
}

func NewRetryHTTPTransport(
	roundTripper http.RoundTripper,
	retryOptions RetryOptions,
	getRequestLogger requestLoggerGetter,
) *RetryHTTPTransport {
	return &RetryHTTPTransport{
		RoundTripper:     roundTripper,
		RetryOptions:     retryOptions,
		getRequestLogger: getRequestLogger,
	}
}

func (rt *RetryHTTPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := rt.RoundTripper.RoundTrip(req)
	// Short circuit if the request was successful.
	if err == nil && isResponseOK(resp) {
		return resp, nil
	}

	requestLogger := rt.getRequestLogger(req)
	next := rt.RetryOptions.Start(req, requestLogger)

	// Retry logic
	for {
		sleepDuration, retry := next(resp, err)
		if !retry {
			return resp, err
		}

		// Wait for the specified duration
		time.Sleep(sleepDuration)

		// drain the previous response before retrying
		rt.drainBody(resp, requestLogger)

		// Clone the request as it is not safe the reuse the original request after RoundTrip
		retryRequest, cloneErr := cloneRequest(req)
		if cloneErr != nil {
			requestLogger.Error("Failed to clone request for retry", zap.Error(err))
			return resp, cloneErr
		}

		// Retry the request
		resp, err = rt.RoundTripper.RoundTrip(retryRequest)

		// Short circuit if the request was successful
		if err == nil && isResponseOK(resp) {
			return resp, nil
		}
	}
}

// Start returns a function that decides about the failed attempts of one request.
// It returns the time to wait before the next attempt, or false if there is none.
func (o RetryOptions) Start(req *http.Request, requestLogger *zap.Logger) func(resp *http.Response, err error) (time.Duration, bool) {
	b := backoff.New(o.MaxDuration, o.Interval)
	retries := 0
	return func(resp *http.Response, err error) (time.Duration, bool) {
		if !o.ShouldRetry(err, req, resp) || retries >= o.MaxRetryCount {
			return 0, false
		}
		retries++

		// Check if we should use Retry-After header for 429 responses
		sleepDuration, useRetryAfter := shouldUseRetryAfter(requestLogger, resp, o.MaxDuration)
		if useRetryAfter {
			requestLogger.Debug("Using Retry-After header for 429 response",
				zap.Int("retry", retries),
				zap.String("url", req.URL.String()),
				zap.Duration("retry-after", sleepDuration),
			)
		} else {
			// Use normal backoff for non-429 or 429 without valid Retry-After
			sleepDuration = b.Duration()
			requestLogger.Debug("Retrying request",
				zap.Int("retry", retries),
				zap.String("url", req.URL.String()),
				zap.Duration("sleep", sleepDuration),
			)
		}

		// Test Specific
		if o.OnRetry != nil {
			o.OnRetry(retries, req, resp, sleepDuration, err)
		}
		return sleepDuration, true
	}
}

func (rt *RetryHTTPTransport) drainBody(resp *http.Response, logger *zap.Logger) {
	if resp == nil || resp.Body == nil {
		return
	}

	defer func() {
		err := resp.Body.Close()
		if err != nil {
			logger.Error("Failed draining when closing the body", zap.Error(err))
		}
	}()

	// When we close the body only will go internally marks the persisted connection as true
	// which is important so that it can reuse the connection internally for retrying
	_, err := io.Copy(io.Discard, resp.Body)
	if err != nil {
		logger.Error("Failed draining when discarding the body", zap.Error(err))
	}
}

// cloneRequest clones the request and returns a new request with the same context.
// Reusing a request after RoundTrip is possible but not recommended as it is not safe.
// Other clients that implement retry logic will clone the request and manually rewind
// the body. Rewinding the body is generally only done by the standard library when
// the reader is known to the net/http package. If any round tripper implementation
// wraps the request body, it will not be rewound.
func cloneRequest(req *http.Request) (*http.Request, error) {
	r := req.Clone(req.Context())

	if req.Body == nil || req.Body == http.NoBody {
		return r, nil
	}

	if req.GetBody == nil {
		return r, nil
	}

	clonedBody, err := req.GetBody()
	if err != nil {
		return nil, err
	}

	r.Body = clonedBody
	return r, nil
}

func isResponseOK(resp *http.Response) bool {
	// Ensure we don't wait for no reason when subgraphs don't behave
	// spec-compliant and returns a different status code than 200.
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}
