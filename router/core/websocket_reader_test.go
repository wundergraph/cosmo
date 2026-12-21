package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gobwas/ws"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/internal/wsproto"
)

// The tests below run in synctest bubbles: net.Pipe deadlines follow the bubble's
// fake clock, so timeouts are exact and cost no wall-clock time.

func websocketTestConnection(t *testing.T, ctx context.Context, timeout time.Duration) (*wsConnectionWrapper, net.Conn) {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	conn := newWSConnectionWrapper(ctx, server, timeout, time.Second)
	t.Cleanup(func() { _ = conn.Close() })
	// A read that never returns would deadlock the bubble and abort the whole
	// test binary. Close both ends after an hour of fake time so it fails this test instead.
	watchdog := time.AfterFunc(time.Hour, func() {
		_ = conn.Close()
		_ = client.Close()
	})
	t.Cleanup(func() { watchdog.Stop() })
	return conn, client
}

func clientFrame(op ws.OpCode, final bool, payload string) []byte {
	return ws.MustCompileFrame(ws.MaskFrameInPlace(ws.NewFrame(op, final, []byte(payload))))
}

func TestWebsocketReadTimeoutStartsAtFirstByte(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const timeout = 5 * time.Second
		conn, client := websocketTestConnection(t, t.Context(), timeout)
		conn.reader.MarkInitialized()
		frame := clientFrame(ws.OpText, true, `{"type":"ping"}`)
		var msg map[string]string
		result := make(chan error, 1)
		go func() {
			result <- conn.ReadJSON(&msg)
		}()

		// Stay idle across several read timeouts, then start a partial message.
		time.Sleep(10 * timeout)
		synctest.Wait()
		require.Empty(t, result, "idle read returned before any data arrived")

		_, err := client.Write(frame[:1])
		require.NoError(t, err)

		time.Sleep(timeout - time.Second)
		synctest.Wait()
		require.Empty(t, result, "read ended before the message completed")

		_, err = client.Write(frame[1:])
		require.NoError(t, err)
		require.NoError(t, <-result)
		assert.Equal(t, "ping", msg["type"])
	})
}

func TestWebsocketInitializationDeadline(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		frames []byte
		pong   bool
	}{
		{"ping", clientFrame(ws.OpPing, true, "heartbeat"), true},
		{"pong", clientFrame(ws.OpPong, true, "heartbeat"), false},
		{"binary", clientFrame(ws.OpBinary, true, "ignored"), false},
		{"fragmented binary", append(clientFrame(ws.OpBinary, false, "ignored"), clientFrame(ws.OpContinuation, true, "ignored")...), false},
		{"partial initialization", clientFrame(ws.OpText, false, `{"type":"connection_init"`), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const timeout = 5 * time.Second
				conn, client := websocketTestConnection(t, t.Context(), timeout)
				result := make(chan error, 1)
				start := time.Now()
				go func() {
					var msg json.RawMessage
					result <- conn.ReadJSON(&msg)
				}()

				time.Sleep(timeout - time.Second)
				_, err := client.Write(tc.frames)
				require.NoError(t, err)

				if tc.pong {
					pong, err := ws.ReadFrame(client)
					require.NoError(t, err)
					assert.Equal(t, ws.OpPong, pong.Header.OpCode)
				}

				err = <-result
				assert.ErrorIs(t, err, os.ErrDeadlineExceeded)
				assert.Equal(t, wsproto.CloseKindInitTimeout, wsproto.CloseKindOf(err))
				assert.Equal(t, timeout, time.Since(start), "frames before connection_init must not extend its deadline")
			})
		})
	}
}

func TestWebsocketPongTimeoutBeforeInitialization(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn, client := websocketTestConnection(t, t.Context(), 5*time.Second)
		written := make(chan error, 1)
		go func() {
			_, err := client.Write(clientFrame(ws.OpPing, true, "ping"))
			written <- err
		}()

		// The client never reads, so the pong hits the write timeout first.
		var msg json.RawMessage
		err := conn.ReadJSON(&msg)
		assert.ErrorIs(t, err, os.ErrDeadlineExceeded)
		assert.Equal(t, wsproto.CloseKindNormal, wsproto.CloseKindOf(err), "a pong write timeout must not count as an initialisation timeout")
		assert.NoError(t, <-written)
	})
}

func TestWebsocketPartialMessageTimeout(t *testing.T) {
	t.Parallel()
	frame := clientFrame(ws.OpText, true, `{"type":"ping"}`)
	cases := []struct {
		name string
		data []byte
	}{
		{"header", frame[:1]},
		{"payload", frame[:len(frame)-1]},
		{"continuation", clientFrame(ws.OpText, false, `{"type":`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const timeout = 5 * time.Second
				conn, client := websocketTestConnection(t, t.Context(), timeout)
				conn.reader.MarkInitialized()
				written := make(chan error, 1)
				go func() {
					_, err := client.Write(tc.data)
					written <- err
				}()

				start := time.Now()
				var msg json.RawMessage
				err := conn.ReadJSON(&msg)
				assert.ErrorIs(t, err, os.ErrDeadlineExceeded)
				assert.Equal(t, wsproto.CloseKindNormal, wsproto.CloseKindOf(err), "the initialisation timeout must not apply after initialization")
				assert.Equal(t, timeout, time.Since(start))
				assert.NoError(t, <-written)
			})
		})
	}
}

func TestWebsocketMessageThatIsNotJSON(t *testing.T) {
	t.Parallel()
	for _, initialized := range []bool{false, true} {
		t.Run(fmt.Sprintf("initialized %t", initialized), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				conn, client := websocketTestConnection(t, t.Context(), 5*time.Second)
				if initialized {
					conn.reader.MarkInitialized()
				}
				written := make(chan error, 1)
				go func() {
					_, err := client.Write(clientFrame(ws.OpText, true, "not json"))
					written <- err
				}()

				var msg json.RawMessage
				err := conn.ReadJSON(&msg)
				assert.Equal(t, wsproto.CloseKindInvalidMessage, wsproto.CloseKindOf(err))
				assert.NoError(t, <-written)
			})
		})
	}
}

func TestWebsocketFragmentedMessageWithSlowPing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn, client := websocketTestConnection(t, t.Context(), 5*time.Second)
		conn.reader.MarkInitialized()
		var msg map[string]string
		result := make(chan error, 1)
		go func() {
			result <- conn.ReadJSON(&msg)
		}()

		_, err := client.Write(clientFrame(ws.OpText, false, `{"type":`))
		require.NoError(t, err)

		ping := clientFrame(ws.OpPing, true, "heartbeat")
		_, err = client.Write(ping[:len(ping)-1])
		require.NoError(t, err)

		// The write timeout must start after the control payload arrives,
		// even when the ping interrupts a fragmented message.
		time.Sleep(2 * time.Second) // Longer than the 1s write timeout, within the 5s read timeout.
		_, err = client.Write(ping[len(ping)-1:])
		require.NoError(t, err)

		pong, err := ws.ReadFrame(client)
		require.NoError(t, err)
		assert.Equal(t, ws.OpPong, pong.Header.OpCode)
		assert.Equal(t, "heartbeat", string(pong.Payload))

		_, err = client.Write(clientFrame(ws.OpContinuation, true, `"ping"}`))
		require.NoError(t, err)
		require.NoError(t, <-result)
		assert.Equal(t, "ping", msg["type"])
	})
}

func TestWebsocketCloseInterruptsWriter(t *testing.T) {
	server, client := net.Pipe()
	conn := newWSConnectionWrapper(t.Context(), server, 0, 0)
	t.Cleanup(func() {
		_ = client.Close()
		_ = conn.Close()
	})

	result := make(chan error, 1)
	go func() {
		result <- conn.WriteJSON("blocked")
	}()

	// Consume only the header so the writer stays blocked on its payload.
	require.NoError(t, client.SetReadDeadline(time.Now().Add(time.Second)))
	_, err := ws.ReadHeader(client)
	require.NoError(t, err)

	closed := make(chan error, 1)
	go func() {
		closed <- conn.Close()
	}()
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(time.Second):
		_ = conn.conn.Close()
		<-closed
		t.Fatal("Close blocked behind a writer without a timeout")
	}

	assert.Error(t, <-result)
}

func TestWebsocketIdleAfterTraffic(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		op           ws.OpCode
		initializing bool
	}{
		{"initialization", ws.OpText, true},
		{"text", ws.OpText, false},
		{"ping", ws.OpPing, false},
		{"pong", ws.OpPong, false},
		{"binary", ws.OpBinary, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const timeout = 5 * time.Second
				conn, client := websocketTestConnection(t, t.Context(), timeout)
				if !tc.initializing {
					conn.reader.MarkInitialized()
				}
				result := make(chan error, 1)
				go func() {
					var msg json.RawMessage
					result <- conn.ReadJSON(&msg)
				}()
				_, err := client.Write(clientFrame(tc.op, true, `{}`))
				require.NoError(t, err)

				if tc.op == ws.OpPing {
					pong, err := ws.ReadFrame(client)
					require.NoError(t, err)
					assert.Equal(t, ws.OpPong, pong.Header.OpCode)
				}

				if tc.op == ws.OpText {
					require.NoError(t, <-result)

					conn.reader.MarkInitialized()
					go func() {
						var msg json.RawMessage
						result <- conn.ReadJSON(&msg)
					}()
				}

				// Both a new ReadJSON call and its control/binary frame loop
				// must clear the previous frame's deadline before waiting idle.
				time.Sleep(10 * timeout)
				synctest.Wait()
				require.Empty(t, result, "previous traffic left an idle read deadline")

				_, err = client.Write(clientFrame(ws.OpText, true, `{}`))
				require.NoError(t, err)
				assert.NoError(t, <-result)
			})
		})
	}
}

func TestWebsocketReadAfterCancellation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		initialized bool
	}{
		{name: "initializing", initialized: false},
		{name: "initialized", initialized: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				conn, _ := websocketTestConnection(t, ctx, 5*time.Second)
				if tc.initialized {
					conn.reader.MarkInitialized()
				}
				cancel()
				synctest.Wait() // Let cancellation set its interrupting deadline first.

				start := time.Now()
				var msg json.RawMessage
				assert.ErrorIs(t, conn.ReadJSON(&msg), context.Canceled)
				assert.Equal(t, start, time.Now(), "read after cancellation must return immediately")
			})
		})
	}
}
