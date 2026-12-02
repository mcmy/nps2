package conn

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"testing"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/crypt"
)

func TestClientLinkTCPHalfClose(t *testing.T) {
	crypt.InitTls(tls.Certificate{})
	key := ClientLinkSessionKey("test-verification-key", "test-session")
	crypt.AddTrustedCert("test-verification-key", crypt.GetCertFingerprint(crypt.GetCert()))

	cases := []struct {
		name      string
		encrypted bool
	}{
		{name: "plain"},
		{name: "encrypted", encrypted: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request := bytes.Repeat([]byte("region"), 16<<10)
			response := []byte("received")
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			reply := make(chan []byte, 1)
			client := clientLinkTestPair(t, ctx, key, common.CONN_TCP, tc.encrypted, func(server net.Conn) error {
				payload, err := io.ReadAll(server)
				if err != nil {
					return err
				}
				reply <- payload
				if _, err := server.Write(response); err != nil {
					return err
				}
				return server.(interface{ CloseWrite() error }).CloseWrite()
			})
			if _, err := client.Write(request); err != nil {
				t.Fatal(err)
			}
			if err := client.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(client)
			if err != nil || !bytes.Equal(got, response) {
				t.Fatalf("reply = %q, %v", got, err)
			}
			if got := <-reply; !bytes.Equal(got, request) {
				t.Fatalf("server request length = %d, want %d", len(got), len(request))
			}
		})
	}
}

func TestClientLinkUDPDatagramSizes(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	packets := [][]byte{nil, bytes.Repeat([]byte{42}, 60<<10), []byte("small")}
	key := ClientLinkSessionKey("test-verification-key", "test-session")
	client := clientLinkTestPair(t, ctx, key, common.CONN_UDP, false, func(server net.Conn) error {
		buffer := make([]byte, MaxFramePayload)
		for range packets {
			n, err := server.Read(buffer)
			if err != nil {
				return err
			}
			if _, err := server.Write(buffer[:n]); err != nil {
				return err
			}
		}
		return nil
	})
	buffer := make([]byte, MaxFramePayload)
	for _, packet := range packets {
		if _, err := client.Write(packet); err != nil {
			t.Fatal(err)
		}
		n, err := client.Read(buffer)
		if err != nil || !bytes.Equal(buffer[:n], packet) {
			t.Fatalf("reply length = %d, want %d, error = %v", n, len(packet), err)
		}
	}
}

func clientLinkTestPair(t *testing.T, ctx context.Context, key []byte, network string, encrypted bool, handler func(net.Conn) error) net.Conn {
	t.Helper()
	left, right := net.Pipe()
	stopLeft := CloseClientLinkOnDone(ctx, left)
	stopRight := CloseClientLinkOnDone(ctx, right)
	finished := make(chan error, 1)
	t.Cleanup(func() {
		stopLeft()
		stopRight()
		_ = left.Close()
		_ = right.Close()
		if err := <-finished; err != nil {
			t.Errorf("server: %v", err)
		}
	})
	go func() {
		defer left.Close()
		auth, err := ChallengeClientLink(left, key)
		if err != nil {
			finished <- err
			return
		}
		server, err := auth.DataConn(ctx, left, network, encrypted, true)
		if err != nil {
			finished <- err
			return
		}
		defer server.Close()
		finished <- handler(server)
	}()
	auth, err := ReadClientLinkChallenge(right, key)
	if err != nil {
		t.Fatal(err)
	}
	client, err := auth.DataConn(ctx, right, network, encrypted, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestClientLinkControlAuthentication(t *testing.T) {
	for _, tc := range []struct {
		name, key, kind string
		otherChallenge  bool
		wantOK          bool
	}{
		{name: "authorized", key: "session", kind: ClientLinkListen, wantOK: true},
		{name: "other session", key: "different", kind: ClientLinkListen},
		{name: "other command", key: "session", kind: ClientLinkDial},
		{name: "older challenge", key: "session", kind: ClientLinkListen, otherChallenge: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sender, receiver := net.Pipe()
			defer sender.Close()
			defer receiver.Close()
			auth := &ClientLinkAuth{key: []byte("session")}
			peer := &ClientLinkAuth{key: []byte(tc.key)}
			if tc.otherChallenge {
				peer.challenge[0] = 1
			}
			sent := make(chan error, 1)
			go func() { sent <- peer.Send(sender, tc.kind, ClientLinkListener{Port: 8000}) }()
			var req ClientLinkListener
			err := auth.Receive(receiver, ClientLinkListen, &req)
			if sendErr := <-sent; sendErr != nil {
				t.Fatal(sendErr)
			}
			if (err == nil) != tc.wantOK || (tc.wantOK && req.Port != 8000) {
				t.Fatalf("request accepted = %v, port = %d", err == nil, req.Port)
			}
		})
	}
}
