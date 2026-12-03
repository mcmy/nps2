package rate

import (
	"bytes"
	"io"
	"net"
	"sync"
	"testing"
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
