package pmux

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const testTimeout = 2 * time.Second

func startTestMux(t *testing.T, configure func(*PortMux)) *PortMux {
	t.Helper()
	mux, err := Listen(0, "manager.example", "bridge.example", configure)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mux.Close() })
	return mux
}

func dialMux(t *testing.T, mux *PortMux) net.Conn {
	t.Helper()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(mux.Addr().(*net.TCPAddr).Port))
	c, err := net.DialTimeout("tcp", addr, testTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}
	return c
}

func acceptRoute(t *testing.T, listener net.Listener) net.Conn {
	t.Helper()
	type result struct {
		conn net.Conn
		err  error
	}
	done := make(chan result, 1)
	go func() {
		c, err := listener.Accept()
		done <- result{c, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		t.Cleanup(func() { _ = r.conn.Close() })
		return r.conn
	case <-time.After(testTimeout):
		t.Fatal("route did not receive the first connection")
		return nil
	}
}

func TestPortMuxDispatchesFirstConnectionToSharedRoutes(t *testing.T) {
	var tcp, tlsBridge, ws, manager, httpProxy, httpsProxy net.Listener
	mux := startTestMux(t, func(p *PortMux) {
		tcp = p.GetClientListener()
		tlsBridge = p.GetClientTlsListener()
		ws = p.GetClientWsListener()
		manager = p.GetManagerListener()
		httpProxy = p.GetHttpListener()
		httpsProxy = p.GetHttpsListener()
	})

	t.Run("TCP with delayed Accept", func(t *testing.T) {
		c := dialMux(t, mux)
		payload := []byte("TSTbridge")
		if _, err := c.Write(payload); err != nil {
			t.Fatal(err)
		}
		// The first dial must survive while the bridge installs its consumer.
		time.Sleep(25 * time.Millisecond)
		server := acceptRoute(t, tcp)
		checkPayload(t, server, payload)
	})

	t.Run("HTTP request with a long header before Host", func(t *testing.T) {
		c := dialMux(t, mux)
		payload := []byte("POST / HTTP/1.1\r\nX-Prefix: " + strings.Repeat("a", 5000) +
			"\r\nhOsT: site.example:8080\r\nContent-Length: 4\r\n\r\ndata")
		if _, err := c.Write(payload); err != nil {
			t.Fatal(err)
		}
		checkPayload(t, acceptRoute(t, httpProxy), payload)
	})

	t.Run("HTTP management by Host", func(t *testing.T) {
		c := dialMux(t, mux)
		payload := []byte("GET / HTTP/1.1\r\nHost: manager.example\r\n\r\n")
		if _, err := c.Write(payload); err != nil {
			t.Fatal(err)
		}
		checkPayload(t, acceptRoute(t, manager), payload)
	})

	t.Run("WebSocket upgrade by Host", func(t *testing.T) {
		c := dialMux(t, mux)
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upgrader := websocket.Upgrader{}
			wsConn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = wsConn.Close() }()
			if err := wsConn.WriteMessage(websocket.TextMessage, []byte("bridge")); err != nil {
				t.Error(err)
			}
		})}
		go func() { _ = server.Serve(ws) }()
		t.Cleanup(func() { _ = server.Close() })
		dialer := websocket.Dialer{
			HandshakeTimeout: testTimeout,
			NetDialContext:   func(context.Context, string, string) (net.Conn, error) { return c, nil },
		}
		wsConn, _, err := dialer.Dial("ws://"+c.RemoteAddr().String()+"/ws", http.Header{"Host": []string{"bridge.example"}})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = wsConn.Close() }()
		if err := wsConn.SetReadDeadline(time.Now().Add(testTimeout)); err != nil {
			t.Fatal(err)
		}
		_, msg, err := wsConn.ReadMessage()
		if err != nil || string(msg) != "bridge" {
			t.Fatalf("WebSocket read = %q, %v", msg, err)
		}
	})

	fixture := httptest.NewTLSServer(nil)
	t.Cleanup(fixture.Close)
	cert := fixture.TLS.Certificates[0]
	for _, tc := range []struct {
		name     string
		host     string
		listener net.Listener
	}{
		{"TLS bridge by SNI", "bridge.example", tlsBridge},
		{"TLS bridge without SNI", "", tlsBridge},
		{"HTTPS by SNI", "site.example", httpsProxy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := dialMux(t, mux)
			client := tls.Client(raw, &tls.Config{ServerName: tc.host, InsecureSkipVerify: true})
			done := make(chan error, 1)
			go func() {
				_, err := client.Write([]byte("encrypted"))
				done <- err
			}()
			server := tls.Server(acceptRoute(t, tc.listener), &tls.Config{Certificates: []tls.Certificate{cert}})
			checkPayload(t, server, []byte("encrypted"))
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func checkPayload(t *testing.T, c net.Conn, expected []byte) {
	t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(expected))
	if _, err := io.ReadFull(c, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, expected) {
		t.Fatalf("received %d bytes, first %q, want %d bytes, first %q", len(got), got[:min(len(got), 32)], len(expected), expected[:min(len(expected), 32)])
	}
}

func TestPortMuxCloseDiscardsPendingConnections(t *testing.T) {
	var idle, active net.Listener
	mux := startTestMux(t, func(p *PortMux) {
		idle = p.GetClientListener()
		active = p.GetManagerListener()
	})
	owned := dialMux(t, mux)
	if _, err := io.WriteString(owned, "GET / HTTP/1.0\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	server := acceptRoute(t, active)

	unclassified := dialMux(t, mux)
	unclaimed := dialMux(t, mux)
	if _, err := io.WriteString(unclaimed, "TST"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(testTimeout)
	for {
		mux.mu.Lock()
		count := len(mux.pending)
		mux.mu.Unlock()
		if count == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tracked %d connections, want 2", count)
		}
		time.Sleep(time.Millisecond)
	}

	done := make(chan error, 1)
	go func() {
		_, err := active.Accept()
		done <- err
	}()
	if err := mux.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("blocked Accept returned %v", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("Close did not unblock Accept")
	}
	if _, err := idle.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("closed bridge listener Accept returned %v", err)
	}
	for _, c := range []net.Conn{unclassified, unclaimed} {
		checkPeerClosed(t, c)
	}
	if _, err := io.WriteString(server, "still owned"); err != nil {
		t.Fatal(err)
	}
	checkPayload(t, owned, []byte("still owned"))
}

func TestPortMuxReplacesClosedRoute(t *testing.T) {
	var old net.Listener
	mux := startTestMux(t, func(p *PortMux) { old = p.GetClientListener() })
	if again := mux.GetClientListener(); again != old {
		t.Fatal("getter replaced an active listener")
	}
	unclaimed := dialMux(t, mux)
	if _, err := io.WriteString(unclaimed, "TST"); err != nil {
		t.Fatal(err)
	}
	_ = old.Close()
	checkPeerClosed(t, unclaimed)
	next := mux.GetClientListener()
	if next == old {
		t.Fatal("getter reused a closed listener")
	}
	c := dialMux(t, mux)
	if _, err := io.WriteString(c, "TST"); err != nil {
		t.Fatal(err)
	}
	checkPayload(t, acceptRoute(t, next), []byte("TST"))
}

func TestPortMuxListenReportsBindError(t *testing.T) {
	mux := startTestMux(t, nil)
	port := mux.Addr().(*net.TCPAddr).Port
	again, err := Listen(port, "", "", nil)
	if err == nil || again != nil {
		t.Fatalf("second Listen = %v, %v, want bind error", again, err)
	}
}

func checkPeerClosed(t *testing.T, c net.Conn) {
	t.Helper()
	_, err := c.Read(make([]byte, 1))
	var networkError net.Error
	if err == nil || (errors.As(err, &networkError) && networkError.Timeout()) {
		t.Fatalf("pending connection read = %v, want peer closure", err)
	}
}

func TestPortMuxCloseWithoutListeners(t *testing.T) {
	mux := &PortMux{}
	if err := mux.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPortMuxProcessNilConnection(t *testing.T) {
	mux := &PortMux{}
	mux.process(nil)
}
