package common

import (
	"errors"
	"runtime"
	"syscall"
)

// IsMessageTooLong reports a per-datagram socket error. Later packets can still be sent.
func IsMessageTooLong(err error) bool {
	const wsaEMSGSIZE = syscall.Errno(10040)
	return errors.Is(err, syscall.EMSGSIZE) || (runtime.GOOS == "windows" && errors.Is(err, wsaEMSGSIZE))
}
