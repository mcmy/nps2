package client

import (
	"net"
	"strings"
	"syscall"
	"testing"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/rate"
	"golang.org/x/sys/unix"
)

func TestClientLinkTCPInheritsListenerReceiveBuffer(t *testing.T) {
	// Query a reference socket so the expected value includes kernel clamping.
	ref, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Close()
	raw, err := ref.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var sockErr error
	// 256 KiB/s needs 80 ms of receive capacity. Linux doubles the
	// setsockopt value, so convert the target to the units the kernel accepts.
	const window = (256 << 10) * 80 / 1000
	if err := raw.Control(func(fd uintptr) {
		sockErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF, window/2)
	}); err != nil || sockErr != nil {
		t.Fatalf("set reference receive buffer: %v, %v", err, sockErr)
	}
	buffer := func(s syscall.Conn) int {
		t.Helper()
		raw, err := s.SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		var size int
		if err := raw.Control(func(fd uintptr) {
			size, sockErr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF)
		}); err != nil || sockErr != nil {
			t.Fatalf("read receive buffer: %v, %v", err, sockErr)
		}
		return size
	}
	want := buffer(ref)
	port := ref.Addr().(*net.TCPAddr).Port
	if err := ref.Close(); err != nil {
		t.Fatal(err)
	}
	listener, _, err := listenClientLink(conn.ClientLinkListener{
		Token: strings.Repeat("a", 64), Protocol: common.CONN_TCP, Port: port,
		Ingress: []rate.Budget{{Key: "task", BytesPerSecond: 256 << 10}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if got := buffer(listener.(*net.TCPListener)); got != want {
		t.Fatalf("listener receive buffer = %d, want %d", got, want)
	}
	local, err := net.Dial("tcp4", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	peer, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if got := buffer(peer.(*net.TCPConn)); got != want {
		t.Errorf("inherited receive buffer = %d, want %d", got, want)
	}
}
