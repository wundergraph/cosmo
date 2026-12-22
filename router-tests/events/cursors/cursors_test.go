package cursors

import (
	"bufio"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/events"
	"github.com/wundergraph/cosmo/router-tests/testenv"
)

type subscriptionTransport string

const (
	subscriptionTransportWS  subscriptionTransport = "ws"
	subscriptionTransportSSE subscriptionTransport = "sse"
	EventWaitTimeout                               = time.Second * 30
)

var (
	kafkaTopics         = []string{"employeeUpdated", "employeeUpdatedTwo"}
	availableTransports = []subscriptionTransport{subscriptionTransportWS, subscriptionTransportSSE}
)

// newKafkaRouterConfig returns a fresh config per testenv.Run, because the test environment
// writes to the config it is given and the tests run in parallel.
func newKafkaRouterConfig() *testenv.Config {
	return &testenv.Config{
		RouterConfigJSONTemplate: testenv.ConfigWithEdfsKafkaJSONTemplate,
		EnableKafka:              true,
	}
}

func TestCursors_Negotiation(t *testing.T) {
	t.Parallel()

	if testing.Short() {
		t.Skip("skipping test in short mode.")
	}

	t.Run("router rejects clients who want cursors on non-cursor EDFS subscriptions", func(t *testing.T) {
		t.Parallel()

		for _, transport := range availableTransports {
			t.Run(string(transport), func(t *testing.T) {
				t.Parallel()

				testenv.Run(t, newKafkaRouterConfig(), func(t *testing.T, xEnv *testenv.Environment) {
					events.KafkaEnsureTopicExists(t, xEnv, EventWaitTimeout, kafkaTopics...)

					client := newCursorClient(t, xEnv, transport, nil)
					t.Cleanup(func() { client.close(t) })
					subscribeQueryWithCursors(t, client, "1", nonCursorSubscription, "")
					require.Equal(t, "DELIVERY_GUARANTEE_UNSUPPORTED", client.readErrorCode(t, "1"))
				})
			})
		}
	})

	t.Run("router ignores clients wish fors cursors on non-EDFS subscriptions", func(t *testing.T) {
		t.Parallel()

		for _, transport := range availableTransports {
			t.Run(string(transport), func(t *testing.T) {
				t.Parallel()

				testenv.Run(t, newKafkaRouterConfig(), func(t *testing.T, xEnv *testenv.Environment) {
					client := newCursorClient(t, xEnv, transport, nil)
					t.Cleanup(func() { client.close(t) })
					subscribeQueryWithCursors(t, client, "1", nonEdfsSubscription, "")

					// the subscription works as usual, but no cursor is issued
					gotID, payload := client.readNext(t)
					require.Equal(t, "1", gotID)
					require.JSONEq(t, `{"countEmp":0}`, string(payload.Data))
					require.Empty(t, payload.Extensions.StreamsCursor)
				})
			})
		}
	})
}

// runExpiredKeyAttempt runs the expired key scenario with a key that expires keyLifetime after the router
// config is built. It returns true without asserting anything if key 2 expired before it signed the first
// cursor, which only says that the attempt was too slow, not that the router is wrong.
// cursorNextPayload is the payload of a graphql-transport-ws next message
// of a subscription that negotiated the cursor delivery guarantee.
type cursorNextPayload struct {
	Data       json.RawMessage `json:"data"`
	Extensions struct {
		StreamsCursor string `json:"streamsCursor"`
	} `json:"extensions"`
}

// nonCursorSubscription is an EDFS Kafka subscription whose field does not enable the cursor delivery guarantee.
const nonCursorSubscription = `subscription { employeeUpdatedMyKafka(employeeID: 1) { id } }`

// nonEdfsSubscription is a subscription served by a regular subgraph.
const nonEdfsSubscription = `subscription { countEmp(max: 1, intervalMilliseconds: 100) }`

// cursorClient is a client of the cursor-enabled Kafka field, independent of the transport.
type cursorClient interface {
	// subscribe subscribes under id with the given query and request extensions. An SSE connection carries
	// a single subscription, so it only remembers id for the messages it reads.
	subscribe(t *testing.T, id string, query string, extensions map[string]string)
	// readNext reads the next message, asserts it is a next message and returns the id of its
	// subscription and its payload.
	readNext(t *testing.T) (string, cursorNextPayload)
	// readErrorCode reads the next message, asserts it is a terminal error of subscription id
	// and returns the code of its first error.
	readErrorCode(t *testing.T, id string) string
	// complete stops subscription id.
	complete(t *testing.T, id string)
	// close closes the connection.
	close(t *testing.T)
}

// newCursorClient opens a connection of the given transport, "ws" or "sse".
func newCursorClient(t *testing.T, xEnv *testenv.Environment, transport subscriptionTransport, header http.Header) cursorClient {
	t.Helper()

	switch transport {
	case subscriptionTransportWS:
		return &wsCursorClient{conn: xEnv.InitGraphQLWebSocketConnection(header, nil, nil)}
	case subscriptionTransportSSE:
		ctx, cancel := context.WithTimeout(xEnv.Context, EventWaitTimeout)
		return &sseCursorClient{xEnv: xEnv, header: header, ctx: ctx, cancel: cancel}
	default:
		t.Fatalf("unknown transport %q", transport)
		return nil
	}
}

type wsCursorClient struct {
	conn *websocket.Conn
}

func (c *wsCursorClient) subscribe(t *testing.T, id string, query string, extensions map[string]string) {
	t.Helper()

	payload, err := json.Marshal(map[string]any{"query": query, "extensions": extensions})
	require.NoError(t, err)
	require.NoError(t, testenv.WSWriteJSON(t, c.conn, testenv.WebSocketMessage{ID: id, Type: "subscribe", Payload: payload}))
}

func (c *wsCursorClient) readNext(t *testing.T) (string, cursorNextPayload) {
	t.Helper()

	var msg testenv.WebSocketMessage
	require.NoError(t, testenv.WSReadJSON(t, c.conn, &msg))
	require.Equal(t, "next", msg.Type, "unexpected message: %s", msg.Payload)

	var payload cursorNextPayload
	require.NoError(t, json.Unmarshal(msg.Payload, &payload))
	return msg.ID, payload
}

func (c *wsCursorClient) readErrorCode(t *testing.T, id string) string {
	t.Helper()

	var msg testenv.WebSocketMessage
	require.NoError(t, testenv.WSReadJSON(t, c.conn, &msg))
	require.Equal(t, "error", msg.Type, "unexpected message: %s", msg.Payload)
	require.Equal(t, id, msg.ID)
	return firstErrorCode(t, msg.Payload)
}

func (c *wsCursorClient) complete(t *testing.T, id string) {
	t.Helper()

	require.NoError(t, testenv.WSWriteJSON(t, c.conn, testenv.WebSocketMessage{ID: id, Type: "complete"}))
}

func (c *wsCursorClient) close(t *testing.T) {
	t.Helper()

	// The connection may already be closed, as close is also registered as a cleanup.
	_ = c.conn.Close()
}

// sseCursorClient carries a single subscription: the GET request that opens the event stream.
type sseCursorClient struct {
	xEnv   *testenv.Environment
	header http.Header
	ctx    context.Context
	cancel context.CancelFunc

	id     string
	respCh chan *http.Response
	body   *bufio.Reader
	resp   *http.Response
}

func (c *sseCursorClient) subscribe(t *testing.T, id string, query string, extensions map[string]string) {
	t.Helper()
	require.Nil(t, c.respCh, "an SSE connection carries a single subscription")

	rawExtensions, err := json.Marshal(extensions)
	require.NoError(t, err)

	q := url.Values{}
	q.Set("query", query)
	q.Set("extensions", string(rawExtensions))

	req, err := http.NewRequestWithContext(c.ctx, http.MethodGet, c.xEnv.GraphQLRequestURL()+"?"+q.Encode(), nil)
	require.NoError(t, err)
	maps.Copy(req.Header, c.header)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Accept-Encoding", "identity")

	// The router may only send the response headers together with the first event,
	// so the request must not block the caller.
	c.id = id
	c.respCh = make(chan *http.Response, 1)
	go func() {
		resp, err := c.xEnv.RouterClient.Do(req)
		if err != nil {
			close(c.respCh)
			return
		}
		c.respCh <- resp
	}()
}

// openBody waits for the response headers of the event stream.
func (c *sseCursorClient) openBody(t *testing.T) {
	t.Helper()
	require.NotNil(t, c.respCh, "subscribe first")

	if c.body == nil {
		resp, ok := <-c.respCh
		require.True(t, ok, "could not open the event stream")
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
		c.resp = resp
		c.body = bufio.NewReader(resp.Body)
	}
}

func (c *sseCursorClient) readNext(t *testing.T) (string, cursorNextPayload) {
	t.Helper()
	c.openBody(t)

	require.Equal(t, "event: next", testenv.ReadSSEField(t, c.body))
	data, ok := strings.CutPrefix(testenv.ReadSSEField(t, c.body), "data: ")
	require.True(t, ok, "expected a data field")

	var payload cursorNextPayload
	require.NoError(t, json.Unmarshal([]byte(data), &payload))
	return c.id, payload
}

func (c *sseCursorClient) readErrorCode(t *testing.T, id string) string {
	t.Helper()
	require.Equal(t, id, c.id)
	c.openBody(t)

	require.Equal(t, "event: next", testenv.ReadSSEField(t, c.body))
	data, ok := strings.CutPrefix(testenv.ReadSSEField(t, c.body), "data: ")
	require.True(t, ok, "expected a data field")
	return firstErrorCode(t, []byte(data))
}

// firstErrorCode returns the extensions code of the first error of a GraphQL response or error list.
func firstErrorCode(t *testing.T, raw []byte) string {
	t.Helper()

	type gqlError struct {
		Extensions struct {
			Code string `json:"code"`
		} `json:"extensions"`
	}
	var list []gqlError
	if err := json.Unmarshal(raw, &list); err != nil {
		var resp struct {
			Errors []gqlError `json:"errors"`
		}
		require.NoError(t, json.Unmarshal(raw, &resp), "unexpected payload: %s", raw)
		list = resp.Errors
	}
	require.NotEmpty(t, list, "unexpected payload: %s", raw)
	return list[0].Extensions.Code
}

// complete ends the stream, as the client closing the request is how an SSE subscription stops.
func (c *sseCursorClient) complete(t *testing.T, _ string) {
	t.Helper()

	c.close(t)
}

func (c *sseCursorClient) close(t *testing.T) {
	t.Helper()

	c.cancel()
	if c.resp != nil {
		_ = c.resp.Body.Close()
	}
}

// subscribeQueryWithCursors subscribes under id with query, asking for the cursor delivery guarantee.
// A non-empty resumeCursor resumes the subscription from it.
func subscribeQueryWithCursors(t *testing.T, c cursorClient, id string, query string, resumeCursor string) {
	t.Helper()

	extensions := map[string]string{"cosmoDeliveryGuarantee": "cursor"}
	if resumeCursor != "" {
		extensions["streamsCursor"] = resumeCursor
	}
	c.subscribe(t, id, query, extensions)
}
