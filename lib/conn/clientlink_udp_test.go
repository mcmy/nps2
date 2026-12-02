package conn

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/crypt"
	"github.com/mcmy/nps2/lib/mux"
)

func TestClientLinkUDPIdleOverMux(t *testing.T) {
	crypt.InitTls(tls.Certificate{})
	crypt.AddTrustedCert("test-udp-key", crypt.GetCertFingerprint(crypt.GetCert()))
	for _, tc := range []struct {
		name      string
		encrypted bool
		request   []byte
	}{
		{name: "plain", request: []byte("request")},
		{name: "encrypted-empty-datagrams", encrypted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const idle = 400 * time.Millisecond
			const packets = 22
			key := ClientLinkSessionKey("test-udp-key", "test-session")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			left, right := net.Pipe()
			source := mux.NewMux(left, "tcp", 60, true)
			target := mux.NewMux(right, "tcp", 60, false)
			defer source.Close()
			defer target.Close()

			pong := []byte("response over the original stream")
			received := make(chan error, 1)
			go func() {
				received <- receiveClientLinkUDP(ctx, target, key, tc.encrypted, idle, tc.request, pong, packets)
			}()

			raw, err := source.NewConnContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			auth, err := ReadClientLinkChallenge(raw, key)
			if err != nil {
				t.Fatal(err)
			}
			data, err := auth.dataConn(ctx, raw, common.CONN_UDP, tc.encrypted, false, idle)
			if err != nil {
				t.Fatal(err)
			}
			defer data.Close()

			reply := make(chan error, 1)
			go func() {
				buffer := make([]byte, len(pong))
				n, err := data.Read(buffer)
				if err == nil && !bytes.Equal(buffer[:n], pong) {
					err = fmt.Errorf("unexpected response: %q", buffer[:n])
				}
				reply <- err
			}()

			ticker := time.NewTicker(50 * time.Millisecond)
			defer ticker.Stop()
			for i := range packets {
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-ticker.C:
				}
				packet := tc.request
				if i%2 == 0 {
					packet = nil
				}
				if _, err := data.Write(packet); err != nil {
					t.Fatalf("one-way write %d: %v", i, err)
				}
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case err := <-reply:
				if err != nil {
					t.Fatalf("first response after one-way traffic: %v", err)
				}
			}
			select {
			case <-ctx.Done():
				t.Fatal("idle stream was not reclaimed")
			case err := <-received:
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func receiveClientLinkUDP(ctx context.Context, target *mux.Mux, key []byte, encrypted bool, idle time.Duration, req, pong []byte, packets int) error {
	raw, err := target.Accept()
	if err != nil {
		return err
	}
	auth, err := ChallengeClientLink(raw, key)
	if err != nil {
		return err
	}
	data, err := auth.dataConn(ctx, raw, common.CONN_UDP, encrypted, true, idle)
	if err != nil {
		return err
	}
	defer data.Close()

	buffer := make([]byte, MaxFramePayload)
	for i := range packets {
		n, err := data.Read(buffer)
		if err != nil {
			return fmt.Errorf("receive one-way datagram %d: %w", i, err)
		}
		want := req
		if i%2 == 0 {
			want = nil
		}
		if !bytes.Equal(buffer[:n], want) {
			return fmt.Errorf("packet %d = %q, want %q", i, buffer[:n], want)
		}
	}
	if _, err := data.Write(pong); err != nil {
		return fmt.Errorf("write first response: %w", err)
	}
	replied := time.Now()
	if n, err := data.Read(buffer); err == nil || n != 0 {
		return fmt.Errorf("idle read = %d, %v, want closed stream", n, err)
	}
	if elapsed := time.Since(replied); elapsed < idle/2 {
		return errors.New("stream closed before the idle period elapsed")
	}
	return nil
}
