package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// deadlineRecorder records every write deadline the writer sets on it.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
	flushErr  error
}

func (r *deadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	r.deadlines = append(r.deadlines, deadline)
	return nil
}

func (r *deadlineRecorder) FlushError() error {
	if r.flushErr != nil {
		return r.flushErr
	}
	r.Flush()
	return nil
}

func TestNegotiateSubscriptionParams(t *testing.T) {
	type args struct {
		r *http.Request
	}
	tests := []struct {
		name string
		args args
		want SubscriptionParams
	}{
		{
			name: "No matching headers/subscribe once",
			args: args{
				r: &http.Request{
					URL: &url.URL{RawQuery: "test"},
					Header: http.Header{
						"Accept": []string{"test,text/event-stream"},
					}}},
			want: SubscriptionParams{
				UseSse:        false,
				SubscribeOnce: false,
				UseMultipart:  false,
			},
		},
		{
			name: "Subscribe once",
			args: args{
				r: &http.Request{
					URL: &url.URL{RawQuery: "wg_subscribe_once"},
					Header: http.Header{
						"Accept": []string{"text/event-stream,application/json"},
					}}},
			want: SubscriptionParams{
				UseSse:        true,
				SubscribeOnce: true,
				UseMultipart:  false,
			},
		},
		{
			name: "SSE with query",
			args: args{
				r: &http.Request{
					URL: &url.URL{RawQuery: "wg_sse"},
					Header: http.Header{
						"Accept": []string{"application/json"},
					}}},
			want: SubscriptionParams{
				UseSse:        true,
				SubscribeOnce: false,
				UseMultipart:  false,
			},
		},
		{
			name: "SSE header",
			args: args{
				r: &http.Request{
					URL: &url.URL{RawQuery: "test"},
					Header: http.Header{
						"Accept": []string{"text/event-stream,application/json"},
					}}},
			want: SubscriptionParams{
				UseSse:        true,
				SubscribeOnce: false,
				UseMultipart:  false,
			},
		},
		{
			name: "Multipart header",
			args: args{
				r: &http.Request{
					URL: &url.URL{RawQuery: "test"},
					Header: http.Header{
						"Accept": []string{"multipart/mixed,application/json"},
					}}},
			want: SubscriptionParams{
				UseSse:        false,
				SubscribeOnce: false,
				UseMultipart:  true,
			},
		},
		{
			name: "Respect q preference (multipart wins)",
			args: args{
				r: &http.Request{
					URL: &url.URL{RawQuery: "test"},
					Header: http.Header{
						"Accept": []string{"text/event-stream;q=0.9,application/json;q=0.8,multipart/mixed;q=1.0"},
					}}},
			want: SubscriptionParams{
				UseSse:        false,
				SubscribeOnce: false,
				UseMultipart:  true,
			},
		},
		{
			name: "Respect order (SSE wins)",
			args: args{
				r: &http.Request{
					URL: &url.URL{RawQuery: "test"},
					Header: http.Header{
						"Accept": []string{"text/event-stream,application/json,multipart/mixed"},
					}}},
			want: SubscriptionParams{
				UseSse:        true,
				SubscribeOnce: false,
				UseMultipart:  false,
			},
		},
		{
			name: "rejects a negative q-value instead of selecting text/event-stream",
			args: args{r: &http.Request{URL: &url.URL{}, Header: http.Header{"Accept": []string{"text/event-stream;q=-0.5"}}}},
			want: SubscriptionParams{},
		},
		{
			name: "rejects text/event-stream when its q-value is 0",
			args: args{r: &http.Request{URL: &url.URL{}, Header: http.Header{"Accept": []string{"text/event-stream;q=0"}}}},
			want: SubscriptionParams{},
		},
		{
			name: "treats a q-value above 1 as 1 so the first media type still wins",
			args: args{r: &http.Request{URL: &url.URL{}, Header: http.Header{"Accept": []string{"application/json, text/event-stream;q=5"}}}},
			want: SubscriptionParams{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equalf(t, tt.want, NegotiateSubscriptionParams(tt.args.r, false), "NegotiateSubscriptionParams(%v)", tt.args.r)
		})
	}
}

func TestGetSubscriptionResponseWriter(t *testing.T) {
	// Headers set on a ResponseWriter are only sent to the client on the first
	// Write/WriteHeader/Flush. An SSE subscription must flush the response head
	// (200 + text/event-stream) as soon as it is established, otherwise clients
	// block until the first message arrives instead of connecting immediately.
	t.Run("flushes the SSE response head before any message is written", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
		req.Header.Set("Accept", sseMimeType)

		_, _, err := GetSubscriptionResponseWriter(resolve.NewContext(t.Context()), req, recorder, false, 0)
		require.NoError(t, err)

		assert.Equal(t, sseMimeType, recorder.Header().Get("Content-Type"))
		assert.True(t, recorder.Flushed, "expected the SSE response head to be flushed before any message is written")
	})

	t.Run("sets the negotiated JSON Content-Type and Vary: Accept for a wg_subscribe_once subscription, and no Content-Type for a streamed one without SSE or multipart", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			query       string
			accept      string
			contentType string
			vary        string
		}{
			{query: WgSubscribeOnceParam, accept: graphqlResponseMime, contentType: "application/graphql-response+json; charset=utf-8", vary: "Accept"},
			{query: WgSubscribeOnceParam, accept: jsonContent, contentType: "application/json; charset=utf-8", vary: "Accept"},
			// Several JSON documents are streamed, so the body is not one graphql-response+json document
			{accept: graphqlResponseMime, contentType: ""},
			{accept: jsonContent, contentType: ""},
		} {
			recorder := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/graphql?"+tc.query, nil)
			req.Header.Set("Accept", tc.accept)

			_, _, err := GetSubscriptionResponseWriter(resolve.NewContext(t.Context()), req, recorder, false, 0)
			require.NoError(t, err)

			assert.Equal(t, tc.contentType, recorder.Header().Get("Content-Type"), "query %q, accept %q", tc.query, tc.accept)
			assert.Equal(t, tc.vary, recorder.Header().Get("Vary"), "query %q, accept %q", tc.query, tc.accept)
		}
	})

	t.Run("sets and clears a deadline for every SSE write and flush", func(t *testing.T) {
		recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
		req.Header.Set("Accept", sseMimeType)

		_, writer, err := GetSubscriptionResponseWriter(resolve.NewContext(t.Context()), req, recorder, false, time.Second)
		require.NoError(t, err)
		require.Len(t, recorder.deadlines, 2, "expected the initial header flush deadline to be set and cleared")
		assert.False(t, recorder.deadlines[0].IsZero())
		assert.True(t, recorder.deadlines[1].IsZero())

		_, err = writer.Write([]byte(`{"data":{"id":1}}`))
		require.NoError(t, err)
		require.NoError(t, writer.Flush())
		require.Len(t, recorder.deadlines, 4, "expected the data frame deadline to be set and cleared")
		assert.False(t, recorder.deadlines[2].Before(recorder.deadlines[0]))
		assert.True(t, recorder.deadlines[3].IsZero())

		require.NoError(t, writer.Heartbeat())
		require.Len(t, recorder.deadlines, 6, "expected the heartbeat deadline to be set and cleared")
		assert.True(t, recorder.deadlines[5].IsZero())

		writer.Complete()
		require.Len(t, recorder.deadlines, 8, "expected the completion frame deadline to be set and cleared")
		assert.True(t, recorder.deadlines[7].IsZero())
	})

	t.Run("propagates an SSE flush error", func(t *testing.T) {
		recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
		req.Header.Set("Accept", sseMimeType)

		_, writer, err := GetSubscriptionResponseWriter(resolve.NewContext(t.Context()), req, recorder, false, 0)
		require.NoError(t, err)

		flushErr := errors.New("flush failed")
		recorder.flushErr = flushErr
		require.ErrorIs(t, writer.Heartbeat(), flushErr)
	})

	t.Run("keeps writing when the response writer does not support write deadlines", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
		req.Header.Set("Accept", sseMimeType)

		_, writer, err := GetSubscriptionResponseWriter(resolve.NewContext(t.Context()), req, recorder, false, time.Second)
		require.NoError(t, err)
		require.NoError(t, writer.Heartbeat())
		assert.True(t, recorder.Flushed)
		assert.Contains(t, recorder.Body.String(), ":heartbeat")
	})

	t.Run("returns an error and cancels the context when the initial SSE flush fails", func(t *testing.T) {
		flushErr := errors.New("flush failed")
		recorder := &deadlineRecorder{
			ResponseRecorder: httptest.NewRecorder(),
			flushErr:         flushErr,
		}
		req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
		req.Header.Set("Accept", sseMimeType)

		resolveCtx, writer, err := GetSubscriptionResponseWriter(
			resolve.NewContext(t.Context()),
			req,
			recorder,
			false,
			time.Second,
		)

		require.ErrorIs(t, err, flushErr)
		assert.ErrorContains(t, err, "flush initial subscription response")
		assert.Nil(t, writer)
		assert.ErrorIs(t, resolveCtx.Context().Err(), context.Canceled)
	})
}

func TestAcceptsGraphQLResponseJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		accept string
		want   bool
	}{
		{name: "returns false when there is no Accept header", accept: "", want: false},
		{name: "returns false when Accept is */*", accept: "*/*", want: false},
		{name: "returns false when Accept is application/json", accept: "application/json", want: false},
		{name: "returns true when Accept is application/graphql-response+json", accept: "application/graphql-response+json", want: true},
		{name: "returns true when Accept is the header recommended by the spec", accept: "application/graphql-response+json, application/json;q=0.9", want: true},
		{name: "returns true when application/json is listed first with an equal q-value", accept: "application/json, application/graphql-response+json", want: true},
		{name: "returns true when */* is listed first with an equal q-value", accept: "*/*, application/graphql-response+json", want: true},
		{name: "returns false when application/json has a higher q-value", accept: "application/graphql-response+json;q=0.5, application/json", want: false},
		{name: "returns true when graphql-response+json has the highest q-value among the JSON types and text/event-stream is preferred", accept: "text/event-stream, application/json;q=0.5, application/graphql-response+json;q=0.8", want: true},
		{name: "returns true when the media type uses mixed case", accept: "Application/GraphQL-Response+JSON", want: true},
		{name: "returns false when graphql-response+json has q=0", accept: "application/graphql-response+json;q=0", want: false},
		{name: "returns false when graphql-response+json has q=0 and */* has q=1", accept: "application/graphql-response+json;q=0, */*;q=1", want: false},
		{name: "returns true when application/json has q=0 and */* has a higher q-value than graphql-response+json", accept: "application/json;q=0, application/graphql-response+json;q=0.8, */*;q=1", want: true},
		{name: "returns true when */* comes before application/json with q=0 and graphql-response+json has a positive q-value", accept: "*/*, application/json;q=0, application/graphql-response+json;q=0.5", want: true},
		{name: "returns true when application/json has q=0 and */* accepts everything else", accept: "application/json;q=0, */*", want: true},
		{name: "returns true when */* has a higher q-value than application/json and graphql-response+json is not listed", accept: "application/json;q=0.5, */*", want: true},
		{name: "returns false when application/json has a higher q-value than */* and graphql-response+json is not listed", accept: "application/json, */*;q=0.5", want: false},
		{name: "returns false when */* has a higher q-value than graphql-response+json", accept: "*/*, application/graphql-response+json;q=0.5", want: false},
		{name: "returns false when application/* has a higher q-value than graphql-response+json", accept: "application/*, application/graphql-response+json;q=0.5", want: false},
		{name: "returns true when graphql-response+json has a higher q-value than */*", accept: "application/graphql-response+json, */*;q=0.8", want: true},
		{name: "returns true when application/json has q=0 and graphql-response+json has a positive q-value", accept: "application/json;q=0, application/graphql-response+json;q=0.1", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := &http.Request{URL: &url.URL{}, Header: http.Header{}}
			if tt.accept != "" {
				r.Header.Set("Accept", tt.accept)
			}
			assert.Equal(t, tt.want, acceptsGraphQLResponseJSON(r))
		})
	}
}
