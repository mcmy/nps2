package rate

import (
	"math"
	"net"
	"strings"
	"syscall"
	"time"
)

// Only a limit fixed for the lifetime of the listener belongs on its socket:
// the window scale negotiated in the handshake survives live rate updates.
func fixedLimit(policy []Budget) int64 {
	var limit int64
	for _, b := range policy {
		if b.live == nil && b.Key != "" && b.BytesPerSecond > 0 && (limit == 0 || b.BytesPerSecond < limit) {
			limit = b.BytesPerSecond
		}
	}
	return limit
}

// Allow for bytes in flight as well as 80 ms of scheduling headroom. Use
// milliseconds to avoid overflow with large bandwidths and long RTTs.
func receiveWindowBytes(limit int64, rtt time.Duration) int {
	ms := int64(80) + 2*min(rtt.Milliseconds(), int64(math.MaxInt32))
	if limit >= int64(math.MaxInt32)*1000/ms {
		return math.MaxInt32
	}
	return int(max(int64(16<<10), limit*ms/1000))
}

// TCPControl prepares local producer sockets before window-scale negotiation.
// On Linux, established connections can also be tuned once RTT is known.
func TCPControl(policy []Budget) func(string, string, syscall.RawConn) error {
	limit := fixedLimit(policy)
	if limit == 0 {
		return nil
	}
	size := receiveWindowBytes(limit, 0)
	return func(network, address string, raw syscall.RawConn) error {
		if !strings.HasPrefix(network, "tcp") {
			return nil
		}
		host, _, _ := net.SplitHostPort(address)
		if !net.ParseIP(host).IsLoopback() {
			return nil
		}
		return raw.Control(func(fd uintptr) {
			// Do not force the kernel to allocate a larger fixed socket buffer.
			if initial, err := receiveBuffer(fd); err == nil && size < initial {
				_ = setReceiveBuffer(fd, size)
			}
		})
	}
}
