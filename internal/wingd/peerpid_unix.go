//go:build linux || darwin

package wingd

import (
	"net"
	"syscall"
)

func socketPeerPID(nc net.Conn) int {
	socket, ok := nc.(syscall.Conn)
	if !ok {
		return 0
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return 0
	}
	var pid int
	if err = raw.Control(func(fd uintptr) { pid = peerPIDFromFD(int(fd)) }); err != nil {
		return 0
	}
	return pid
}
