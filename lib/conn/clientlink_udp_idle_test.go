package conn

import (
	"net"
	"testing"
	"time"
)

// Exercise the idle timer with concurrent Read and Write under the race
// detector independently of existing mux races.
func TestClientLinkUDPIdleConcurrentReadWrite(t *testing.T) {
	const idle = 250 * time.Millisecond
	raw, peer := net.Pipe()
	defer peer.Close()
	data := newClientLinkUDP(raw, idle)
	defer data.Close()
	_ = peer.SetDeadline(time.Now().Add(3 * time.Second))
	framedPeer := WrapFramed(peer)

	reply := make(chan error, 1)
	go func() {
		_, err := data.Read(make([]byte, 1))
		reply <- err
	}()
	sent := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for range 16 {
			<-ticker.C
			if _, err := data.Write(nil); err != nil {
				sent <- err
				return
			}
		}
		sent <- nil
	}()

	for range 16 {
		if n, err := framedPeer.Read(make([]byte, 1)); n != 0 || err != nil {
			t.Fatalf("read empty datagram = %d, %v", n, err)
		}
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if _, err := framedPeer.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := <-reply; err != nil {
		t.Fatalf("read response after one-way traffic: %v", err)
	}
	if n, err := framedPeer.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatalf("idle peer read = %d, %v, want closed stream", n, err)
	} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("idle detector failed to close the stream")
	}
}
