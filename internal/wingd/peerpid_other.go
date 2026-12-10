//go:build !darwin && !linux && !windows

package wingd

import "net"

func socketPeerPID(net.Conn) int { return 0 }
