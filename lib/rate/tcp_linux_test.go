package rate

import (
	"net"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestTCPWindowFollowsLiveLimit(t *testing.T) {
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	peer, err := net.DialTCP("tcp4", nil, l.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	c, err := l.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	raw, err := c.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	control := func(fn func(int) error) {
		t.Helper()
		var socketErr error
		if err := raw.Control(func(fd uintptr) { socketErr = fn(int(fd)) }); err != nil || socketErr != nil {
			t.Fatalf("TCP socket control: %v, %v", err, socketErr)
		}
	}
	var initial int
	// Fill the receive queue before turning on pacing. A large window on
	// an idle socket should remain eligible for normal TCP slow start.
	if err := c.SetReadBuffer(2 << 20); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Write(make([]byte, 512<<10)); err != nil {
		t.Fatal(err)
	}
	// send completion does not imply that the peer has already queued data.
	deadline := time.Now().Add(time.Second)
	for {
		var queued uint32
		control(func(fd int) error { var e error; queued, e = unix.IoctlGetUint32(fd, unix.TIOCINQ); return e })
		if queued >= 192<<10 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d bytes queued", queued)
		}
		time.Sleep(time.Millisecond)
	}
	control(func(fd int) error {
		var e error
		initial, e = unix.GetsockoptInt(fd, unix.IPPROTO_TCP, unix.TCP_WINDOW_CLAMP)
		return e
	})
	var live LiveBudget
	var registry IngressRegistry
	pc := registry.Wrap(c, []Budget{live.Budget()}, false, false)
	defer pc.Close()
	low := 0
	for _, limit := range []int64{1 << 20, 20 << 20, 0} {
		live.SetLimit(limit)
		if _, err := pc.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		control(func(fd int) error {
			v, e := unix.GetsockoptInt(fd, unix.IPPROTO_TCP, unix.TCP_WINDOW_CLAMP)
			switch limit {
			case 1 << 20:
				low = v
				if v >= initial {
					t.Errorf("lower limit: clamp %d, initial %d", v, initial)
				}
			case 20 << 20:
				if v <= low || v < receiveWindowBytes(limit, 0) {
					t.Errorf("raised limit: clamp %d, previous %d", v, low)
				}
			case 0:
				if v != initial {
					t.Errorf("cleared limit: clamp %d, want %d", v, initial)
				}
			}
			return e
		})
	}
}
