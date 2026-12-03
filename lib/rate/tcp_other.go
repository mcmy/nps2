//go:build !linux

package rate

import "net"

// On macOS, FreeBSD, and Windows, SO_RCVBUF disables receive autotuning.
// Keep established sockets on userspace pacing so clearing a live budget
// also clears its backpressure on the existing connection.
type receiveWindow struct{}

func newReceiveWindow(*net.TCPConn) *receiveWindow { return nil }

func (*receiveWindow) update(int64) {}
