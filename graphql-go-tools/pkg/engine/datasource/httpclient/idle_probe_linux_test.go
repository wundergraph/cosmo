package httpclient

import (
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func idleTCPPair(t testing.TB) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	client, err := net.Dial("tcp4", ln.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	peer, err := ln.Accept()
	require.NoError(t, err)
	t.Cleanup(func() { _ = peer.Close() })
	return client, peer
}

func TestIdleTCPProbeRejectsClosedConnectionsAndUnsolicitedData(t *testing.T) {
	for _, tc := range []string{"peer closes", "peer writes"} {
		t.Run(tc, func(t *testing.T) {
			client, peer := idleTCPPair(t)
			probe := newIdleProbe(client)
			require.NotNil(t, probe)
			require.True(t, probe())
			if tc == "peer closes" {
				require.NoError(t, peer.Close())
			} else {
				_, err := peer.Write([]byte("unsolicited"))
				require.NoError(t, err)
			}
			require.Eventually(t, func() bool { return !probe() }, time.Second, time.Millisecond)
		})
	}
}

func TestBorrowingTCPConnectionRejectsAnExpiredOne(t *testing.T) {
	tr := testTransport(t, DirectHTTP1Config{IdleConnTimeout: time.Minute})
	p, done := tr.acquire(hostKey{addr: "host:80"})
	defer done()
	for _, fired := range []bool{false, true} {
		client, _ := idleTCPPair(t)
		c := &directConn{Conn: client, ready: make(chan bool, 1), idleSince: time.Now().Add(-time.Hour), idleProbe: func() bool { return true }}
		c.watchTimer = time.AfterFunc(time.Hour, func() {})
		if fired {
			c.watchTimer.Stop()
			c.ready <- true
		}
		p.idle = append(p.idle, c)
		tr.idle++
		require.Nil(t, tr.take(p, time.Time{}))
	}
}

func TestBorrowingTCPConnectionRechecksSocketAfterWatcherTimeout(t *testing.T) {
	client, peer := net.Pipe()
	defer peer.Close()
	tr := testTransport(t, DirectHTTP1Config{})
	p, done := tr.acquire(hostKey{addr: "host:80"})
	defer done()
	probed := false
	c := &directConn{
		Conn:       client,
		ready:      make(chan bool, 1),
		idleSince:  time.Now(),
		watchTimer: time.AfterFunc(time.Hour, func() {}),
		idleProbe: func() bool {
			probed = true
			return false
		},
	}
	defer client.Close()
	// Model a timer which already ran and a watcher which timed out.
	c.watchTimer.Stop()
	c.ready <- true
	p.idle = append(p.idle, c)
	tr.idle++
	require.Nil(t, tr.take(p, time.Time{}))
	require.True(t, probed)
}
