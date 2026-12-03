package rate

import (
	"bytes"
	"io"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestIngressConcurrentWritersShareBudget(t *testing.T) {
	var registry IngressRegistry
	p := []Budget{{Key: "test", BytesPerSecond: 300 * 1024}}
	var wg sync.WaitGroup
	start := time.Now()
	for range 8 {
		wg.Go(func() {
			raw, peer := net.Pipe()
			defer peer.Close()
			c := registry.Wrap(raw, p, true, false)
			defer c.Close()
			data := bytes.Repeat([]byte("a"), 16<<10)
			done := make(chan error, 1)
			go func() { _, err := c.Write(data); done <- err }()
			buf := make([]byte, len(data))
			if _, err := io.ReadFull(peer, buf); err != nil {
				t.Error(err)
				return
			}
			if err := <-done; err != nil || !bytes.Equal(buf, data) {
				t.Errorf("write failed: %v", err)
			}
		})
	}
	wg.Wait()
	if elapsed := time.Since(start); elapsed < 380*time.Millisecond {
		t.Fatalf("128 KiB through 300 KiB/s shared cap in %v", elapsed)
	}
	if len(registry.buckets) != 0 {
		t.Fatal("active budgets left after close")
	}
}

func TestIngressDatagramDebtAndUnlimited(t *testing.T) {
	var registry IngressRegistry
	i, release := registry.Acquire([]Budget{{Key: "udp", BytesPerSecond: 1024}})
	defer release()
	if !i.AllowPacket(65507) || i.AllowPacket(1) {
		t.Fatal("expected one complete datagram then a drop")
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if registry.Wrap(a, nil, false, false) != a {
		t.Fatal("unlimited socket wrapped")
	}
}

func TestIngressStreamReaderCapsBulkAndReturnsShortReads(t *testing.T) {
	var registry IngressRegistry
	raw, peer := net.Pipe()
	defer peer.Close()
	const maxRead = 524
	policy := []Budget{{Key: "task", BytesPerSecond: 256 << 10}}
	c := registry.Wrap(raw, policy, false, false)
	defer c.Close()
	other, release := registry.Acquire(policy)
	defer release()

	if got := other.chunk(other.limit()); got != maxRead {
		t.Fatalf("bulk-only read size = %d, want %d", got, maxRead)
	}
	if err := c.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = peer.Write([]byte{42})
		_, _ = peer.Write(make([]byte, maxRead*2))
	}()
	buf := make([]byte, maxRead*2)
	if n, err := c.Read(buf); err != nil || n != 1 || buf[0] != 42 {
		t.Fatalf("short read = %d, %v (first byte %d)", n, err, buf[0])
	}
	if got := other.chunk(other.limit()); got != maxRead {
		t.Fatalf("shared read size after a small read = %d, want %d", got, maxRead)
	}
	for range 2 {
		if n, err := c.Read(buf); err != nil || n != maxRead {
			t.Fatalf("bulk read = %d, %v, want %d bytes", n, err, maxRead)
		}
	}
}

// A sparse interactive stream must not need a warm-up packet to compete
// with bulk writers that already occupy the shared budget.
func TestSparseWriteAlongsideSaturatedStreams(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var registry IngressRegistry
		policy := []Budget{{Key: "task", BytesPerSecond: 256 << 10}}
		newStream := func() net.Conn {
			raw, peer := net.Pipe()
			c := registry.Wrap(raw, policy, true, false)
			go func() { _, _ = io.Copy(io.Discard, peer); _ = peer.Close() }()
			return c
		}
		for range 4 {
			bulk := newStream()
			defer bulk.Close()
			go func() { _, _ = bulk.Write(make([]byte, 128<<10)) }()
		}
		probe := newStream()
		defer probe.Close()
		for range 3 {
			time.Sleep(160 * time.Millisecond)
			start := time.Now()
			if _, err := probe.Write(make([]byte, 32)); err != nil {
				t.Fatal(err)
			}
			if d := time.Since(start); d > 12*time.Millisecond {
				t.Fatalf("32 bytes waited %v behind four busy writers", d)
			}
		}
	})
}
