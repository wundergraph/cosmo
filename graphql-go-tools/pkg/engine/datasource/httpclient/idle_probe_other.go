//go:build !linux

package httpclient

import "net"

func newIdleProbe(net.Conn) func() bool { return nil }
