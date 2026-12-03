package transport

import (
	"net"
	"strconv"
	"syscall"
	"testing"
)

func TestPFDestinationNetworkByteOrder(t *testing.T) {
	for _, family := range []uint8{syscall.AF_INET, syscall.AF_INET6} {
		var address [16]byte
		ip := net.IPv4(192, 0, 2, 1).To4()
		if family == syscall.AF_INET6 {
			ip = net.ParseIP("2001:db8::1")
		}
		copy(address[:], ip)
		for _, port := range []int{80, 255, 256, 443, 8080, 65535} {
			wire := [4]byte{byte(port >> 8), byte(port)}
			if got, want := pfDestination(family, address, wire), net.JoinHostPort(ip.String(), strconv.Itoa(port)); got != want {
				t.Errorf("pf destination %s, want %s", got, want)
			}
		}
	}
}
