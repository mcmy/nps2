package rate

import (
	"errors"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func testPacedPipe(t *testing.T, writes bool) (*pacedConn, net.Conn) {
	t.Helper()
	var registry IngressRegistry
	raw, peer := net.Pipe()
	c := registry.Wrap(raw, []Budget{{Key: "client", BytesPerSecond: 4000}, {Key: "task", BytesPerSecond: 4000}}, writes, false).(*pacedConn)
	t.Cleanup(func() { c.Close(); peer.Close() })
	return c, peer
}

func TestPacedReadDeadlineAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, peer := testPacedPipe(t, false)
		c.ingress.AllowPacket(512)
		go func() {
			peer.Write([]byte("abcdefgh"))
			peer.Write([]byte("ij"))
		}()
		start := time.Now()
		c.SetReadDeadline(start.Add(25 * time.Millisecond))
		buf := make([]byte, 8)
		n, err := c.Read(buf)
		if n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != 25*time.Millisecond {
			t.Fatalf("read = %d, %v after %v", n, err, time.Since(start))
		}
		clear(buf)
		c.SetReadDeadline(time.Time{})
		c.SetWriteDeadline(start) // opposite direction must not interrupt the retry
		for _, want := range []string{"ab", "cdefgh", "ij"} {
			n, err := c.Read(buf[:len(want)])
			if err != nil || string(buf[:n]) != want {
				t.Fatalf("read = %q, %v; want %q", buf[:n], err, want)
			}
		}
	})
}

func TestPacedPendingWriteDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, peer := testPacedPipe(t, true)
		// Only the second bucket is in debt. A timeout must refund both.
		debt := c.ingress.buckets[1]
		debt.Get(20)
		atomic.StoreInt64(&debt.tat, debt.nowNs()+int64(time.Second))
		done := make(chan error, 1)
		go func() { _, err := c.Write([]byte("abcd")); done <- err }()
		synctest.Wait()
		c.SetDeadline(time.Now().Add(10 * time.Millisecond))
		c.SetWriteDeadline(time.Now().Add(25 * time.Millisecond))
		c.SetReadDeadline(time.Now())
		start := time.Now()
		if err := <-done; !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != 25*time.Millisecond {
			t.Fatalf("write = %v after %v", err, time.Since(start))
		}
		if atomic.LoadInt64(&c.ingress.buckets[0].bytesAcc) != 0 || atomic.LoadInt64(&debt.bytesAcc) != 20 {
			t.Fatal("timeout retained capacity")
		}
		c.SetWriteDeadline(time.Time{})
		go func() { io.Copy(io.Discard, peer) }()
		if n, err := c.Write([]byte("abcd")); n != 4 || err != nil {
			t.Fatalf("retry = %d, %v", n, err)
		}
	})
}

func TestPacedPartialWriteRefund(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, peer := testPacedPipe(t, true)
		go peer.Read(make([]byte, 3))
		c.SetWriteDeadline(time.Now().Add(25 * time.Millisecond))
		n, err := c.Write([]byte("abcdefgh"))
		if n != 3 || !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("write = %d, %v", n, err)
		}
		for _, b := range c.ingress.buckets {
			if got := atomic.LoadInt64(&b.bytesAcc); got != 3 {
				t.Fatalf("charged %d bytes, want 3", got)
			}
		}
	})
}

func TestPacedCloseWakesWaiter(t *testing.T) {
	for _, writes := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			c, peer := testPacedPipe(t, writes)
			c.ingress.AllowPacket(1000)
			done := make(chan error, 1)
			go func() {
				var err error
				if writes {
					_, err = c.Write([]byte("a"))
				} else {
					go peer.Write([]byte("a"))
					_, err = c.Read(make([]byte, 1))
				}
				done <- err
			}()
			synctest.Wait()
			start := time.Now()
			c.Close()
			if err := <-done; !errors.Is(err, net.ErrClosed) || time.Since(start) != 0 {
				t.Fatalf("close: %v after %v", err, time.Since(start))
			}
		})
	}
}
