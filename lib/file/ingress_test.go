package file

import (
	"github.com/mcmy/nps2/lib/rate"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

func TestClientIngressHotUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &Client{Id: 7}
		task := &Tunnel{Client: client}
		var registry rate.IngressRegistry
		policy := task.LocalIngressPolicy("upload")
		listener, release := registry.Acquire(policy)
		defer release()
		raw, peer := net.Pipe()
		c := registry.Wrap(raw, policy, true, false)
		defer c.Close()
		defer peer.Close()
		go io.Copy(io.Discard, peer)
		write := func(size int) <-chan error {
			done := make(chan error, 1)
			go func() { _, err := c.Write(make([]byte, size)); done <- err }()
			synctest.Wait()
			return done
		}
		if listener.Limited() || len(task.IngressPolicy("upload")) != 0 {
			t.Fatal("initially limited")
		}
		if err := <-write(16); err != nil {
			t.Fatal(err)
		}
		client.SetRateLimit(1)
		if !listener.Limited() || !listener.AllowPacket(1024) {
			t.Fatal("old UDP listener failed to acquire")
		}
		fresh, releaseFresh := registry.Acquire(task.LocalIngressPolicy("upload"))
		defer releaseFresh()
		if fresh.AllowPacket(1) {
			t.Fatal("new listener bypassed shared client debt")
		}
		done := write(16)
		select {
		case <-done:
			t.Fatal("existing stream bypassed UDP debt")
		default:
		}
		start := time.Now()
		client.SetRateLimit(64)
		if err := <-done; err != nil || time.Since(start) != 0 {
			t.Fatalf("speed-up: %v after %v", err, time.Since(start))
		}
		if !fresh.AllowPacket(65536) {
			t.Fatal("unable to create new debt")
		}
		done = write(16)
		start = time.Now()
		client.SetRateLimit(0)
		if err := <-done; err != nil || time.Since(start) != 0 {
			t.Fatalf("clear: %v after %v", err, time.Since(start))
		}
		if fresh.Limited() || listener.Limited() {
			t.Fatal("clear failed")
		}
	})
}

func TestClientIngressClearPreservesTaskBudget(t *testing.T) {
	client := &Client{}
	client.SetRateLimit(64)
	task := &Tunnel{Client: client, RateLimit: 1}
	var reg rate.IngressRegistry
	ingress, release := reg.Acquire(task.LocalIngressPolicy("upload"))
	defer release()
	if !ingress.AllowPacket(65536) {
		t.Fatal("first datagram rejected")
	}
	snapshot := task.IngressPolicy("upload")
	client.SetRateLimit(0)
	if !ingress.Limited() || ingress.AllowPacket(1) {
		t.Fatal("clear discarded task debt")
	}
	if len(snapshot) != 2 || snapshot[0].BytesPerSecond != 64*1024 || len(task.IngressPolicy("upload")) != 1 {
		t.Fatal("remote policy changed in flight")
	}
}
