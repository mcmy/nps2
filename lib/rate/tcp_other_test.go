//go:build !linux && (unix || windows)

package rate

import (
	"net"
	"testing"
	"time"
)

func TestTCPLiveBudgetPreservesReceiveBuffer(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	peer, err := net.DialTCP("tcp4", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	producer, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close()
	if err := producer.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	raw, err := producer.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	buffer := func() int {
		t.Helper()
		var size int
		var socketErr error
		if err := raw.Control(func(fd uintptr) { size, socketErr = receiveBuffer(fd) }); err != nil || socketErr != nil {
			t.Fatalf("read TCP receive buffer: %v, %v", err, socketErr)
		}
		return size
	}
	initial := buffer()
	var live LiveBudget
	var registry IngressRegistry
	paced := registry.Wrap(producer, []Budget{{Key: "task", BytesPerSecond: 8 << 20}, live.Budget()}, false, false)
	defer paced.Close()
	for _, limit := range []int64{1 << 10, 2 << 20, 0} {
		live.SetLimit(limit)
		var payload [1]byte
		if _, err := peer.Write(payload[:]); err != nil {
			t.Fatal(err)
		}
		if _, err := paced.Read(payload[:]); err != nil {
			t.Fatal(err)
		}
		if got := buffer(); got != initial {
			t.Fatalf("receive buffer at %d B/s = %d, want %d", limit, got, initial)
		}
	}
}
