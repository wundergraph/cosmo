//go:build unix

package core

import "syscall"

const canPeek = true

func disconnected(c tcpSocket) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return true
	}
	closed := false
	err = raw.Control(func(fd uintptr) {
		var buf [1]byte
		n, _, err := syscall.Recvfrom(int(fd), buf[:], syscall.MSG_PEEK)
		// Go TCP descriptors are nonblocking. EAGAIN means the peer is still connected.
		closed = (n == 0 && err == nil) ||
			(err != nil && err != syscall.EAGAIN && err != syscall.EWOULDBLOCK && err != syscall.EINTR)
	})
	return err != nil || closed
}
