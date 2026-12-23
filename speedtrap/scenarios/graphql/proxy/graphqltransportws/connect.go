package graphqltransportws

import (
	"github.com/gobwas/ws"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/speedtrap"
)

// DuplicateConnectionInitClosesSocket verifies that sending a second
// connection_init after acknowledgment terminates the connection with close
// code 4429 per the graphql-transport-ws spec.
var DuplicateConnectionInitClosesSocket = speedtrap.Scenario{
	Name: "duplicate connection init closes socket with 4429",
	Run: func(s *speedtrap.S) {
		c := clientHandshake(s)

		// Second init — server must close with 4429
		require.NoError(s, c.Send(`{"type":"connection_init"}`))

		cf, err := c.ReadControl()
		require.NoError(s, err)
		require.Equal(s, ws.OpClose, cf.OpCode)
		code, reason := cf.CloseData()
		require.Equal(s, ws.StatusCode(4429), code, "close code should be 4429, got %d", int(code))
		require.Equal(s, "Too many initialisation requests", reason)
	},
}

// readOnlyCloseFrame reads the close frame, reports any message the server sent
// before it, and returns the close code and reason.
func readOnlyCloseFrame(s *speedtrap.S, c *speedtrap.ConnectionHandle) (ws.StatusCode, string) {
	cf, err := c.ReadControl()
	require.NoError(s, err)
	require.Equal(s, ws.OpClose, cf.OpCode)

	// ReadControl skips messages. After Drop, Read returns one that arrived
	// before the close frame, or fails at once instead of waiting for a server
	// that keeps the TCP connection open.
	require.NoError(s, c.Drop())
	msg, err := c.Read()
	assert.Error(s, err, "server sent a message before the close frame: %s", msg)

	return cf.CloseData()
}

// MissingConnectionInitClosesSocket verifies that a client that never sends
// connection_init is disconnected with close code 4408 per the
// graphql-transport-ws spec, and that no other message is sent. The target must
// be configured with an initialisation timeout below HarnessConfig.Timeout.
var MissingConnectionInitClosesSocket = speedtrap.Scenario{
	Name: "missing connection init closes socket with 4408",
	Run: func(s *speedtrap.S) {
		c, err := s.Client(speedtrap.WithClientSubprotocol("graphql-transport-ws"))
		require.NoError(s, err)

		code, reason := readOnlyCloseFrame(s, c)
		require.Equal(s, ws.StatusCode(4408), code, "close code should be 4408, got %d", int(code))
		require.Equal(s, "Connection initialisation timeout", reason)
	},
}

// SubscribeBeforeAckClosesSocket verifies that sending a subscribe message
// before the connection is acknowledged terminates the connection with close
// code 4401 per the graphql-transport-ws spec, and that no other message is
// sent.
var SubscribeBeforeAckClosesSocket = speedtrap.Scenario{
	Name: "subscribe before connection ack closes socket with 4401",
	Run: func(s *speedtrap.S) {
		c, err := s.Client(speedtrap.WithClientSubprotocol("graphql-transport-ws"))
		require.NoError(s, err)

		// Send subscribe without init — server must close with 4401
		require.NoError(s, c.Send(`{"id":"1","type":"subscribe","payload":{"query":"subscription{streamA {key}}"}}`))

		code, reason := readOnlyCloseFrame(s, c)
		require.Equal(s, ws.StatusCode(4401), code)
		require.Equal(s, "Unauthorized", reason)
	},
}

// UnknownMessageTypeClosesSocket verifies that sending an unknown message
// type results in an immediate close with code 4400 per the
// graphql-transport-ws spec.
var UnknownMessageTypeClosesSocket = speedtrap.Scenario{
	Name: "unknown message type closes socket with 4400",
	Run: func(s *speedtrap.S) {
		c := clientHandshake(s)

		// Send a bogus message type — server must close with 4400
		require.NoError(s, c.Send(`{"type":"bogus"}`))

		cf, err := c.ReadControl()
		require.NoError(s, err)
		require.Equal(s, ws.OpClose, cf.OpCode)
		code, _ := cf.CloseData()
		require.Equal(s, ws.StatusCode(4400), code)
	},
}

// NonJSONMessageClosesSocket verifies that sending a message that is not JSON
// results in an immediate close with code 4400 per the graphql-transport-ws
// spec.
var NonJSONMessageClosesSocket = speedtrap.Scenario{
	Name: "message that is not JSON closes socket with 4400",
	Run: func(s *speedtrap.S) {
		c := clientHandshake(s)

		require.NoError(s, c.Send(`not json`))

		code, _ := readOnlyCloseFrame(s, c)
		require.Equal(s, ws.StatusCode(4400), code, "close code should be 4400, got %d", int(code))
	},
}
