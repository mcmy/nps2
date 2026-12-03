package rate

import "golang.org/x/sys/unix"

func setReceiveBuffer(fd uintptr, size int) error {
	// Linux doubles the SO_RCVBUF request for kernel bookkeeping. Use the
	// same units for the requested capacity and the value reported below.
	return unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF, size/2)
}

func receiveBuffer(fd uintptr) (int, error) {
	return unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF)
}
