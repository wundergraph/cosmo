//go:build !unix

package core

const canPeek = false

func disconnected(tcpSocket) bool { return false }
