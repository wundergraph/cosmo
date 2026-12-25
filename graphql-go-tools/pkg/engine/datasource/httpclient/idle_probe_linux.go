package httpclient

import (
	"net"
	"syscall"
)

// newIdleProbe checks the nonblocking socket for a FIN, an error, or
// unsolicited data before reusing it. Any of those requires closing it.
// TLS and wrapped connections must be checked through their own reader.
func newIdleProbe(conn net.Conn) func() bool {
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return nil
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return nil
	}
	var idle bool
	var sample [1]byte
	probe := func(fd uintptr) {
		for {
			_, err := syscall.Read(int(fd), sample[:])
			if err != syscall.EINTR {
				idle = err == syscall.EAGAIN
				return
			}
		}
	}
	return func() bool { return raw.Control(probe) == nil && idle }
}
