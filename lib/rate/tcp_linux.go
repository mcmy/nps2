package rate

import (
	"net"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type receiveWindow struct {
	raw               syscall.RawConn
	next              time.Time
	limit             int64
	original, applied int
}

func newReceiveWindow(tcp *net.TCPConn) *receiveWindow {
	raw, err := tcp.SyscallConn()
	if err != nil {
		return nil
	}
	return &receiveWindow{raw: raw}
}

// The serialized reader samples at most once per second unless the active
// budget changed. This only runs on sockets dedicated to a single stream.
func (w *receiveWindow) update(limit int64) {
	if limit == 0 && w.applied == 0 {
		w.limit = 0
		return
	}
	now := time.Now()
	if limit == w.limit && now.Before(w.next) {
		return
	}
	w.limit, w.next = limit, now.Add(time.Second)
	_ = w.raw.Control(func(fd uintptr) { w.tune(fd, limit) })
}

// TCP_WINDOW_CLAMP bounds the advertised window while leaving kernel
// receive-memory autotuning enabled. Keep the negotiated TCP scale.
func (w *receiveWindow) tune(fd uintptr, limit int64) {
	current, err := unix.GetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_WINDOW_CLAMP)
	if err != nil || current <= 0 {
		return
	}
	// Autotuning may raise the clamp after our last sample.
	if current != w.applied {
		w.original = current
	}
	size := w.original
	if limit > 0 {
		info, err := unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO)
		if err != nil || info.Rtt == 0 {
			return
		}
		// On loopback and jumbo-MTU links an established socket may use very
		// large segments. A window below a few segments can stall window updates.
		size = max(receiveWindowBytes(limit, time.Duration(info.Rtt)*time.Microsecond), 4*int(info.Advmss))
		if w.applied == 0 {
			if size >= current {
				return
			}
			// Leave slow start alone while userspace keeps up. A large advertised
			// window alone does not imply that data is actually queued.
			queued, err := unix.IoctlGetUint32(int(fd), unix.TIOCINQ)
			if err != nil || queued < uint32(size/2) {
				return
			}
		}
	}
	if size != current && unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_WINDOW_CLAMP, size) != nil {
		return
	}
	w.applied = size
	if limit == 0 {
		w.applied = 0
	}
}
