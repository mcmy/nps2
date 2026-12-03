package connection

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/mcmy/nps2/lib/pmux"
)

func loadPortMuxConfig(t *testing.T, config string) {
	t.Helper()
	if err := beego.LoadAppConfig("ini", writeTestConfig(t, config)); err != nil {
		t.Fatal(err)
	}
	InitConnectionService()
	t.Cleanup(resetSharedListeners)
}

func requireIPv6Loopback(t *testing.T) {
	t.Helper()
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	_ = l.Close()
}

func TestPortMuxGroupsByListenIP(t *testing.T) {
	requireIPv6Loopback(t)
	for _, enableWS := range []bool{false, true} {
		t.Run(fmt.Sprintf("IPv6 shared=%t", enableWS), func(t *testing.T) {
			port := getAvailablePort(t)
			loadPortMuxConfig(t, fmt.Sprintf(`
bridge_ip=127.0.0.1
bridge_host=bridge.example
bridge_port=%[1]d
bridge_tls_ip=0.0.0.0
bridge_tls_port=%[1]d
bridge_ws_ip=::1
bridge_ws_port=%[1]d
bridge_wss_ip=::1
bridge_wss_port=%[1]d
web_ip=::ffff:127.0.0.1
web_port=%[1]d
http_proxy_ip=::1
http_proxy_port=%[1]d
`, port))
			if err := StartPortMux(true, false, enableWS, false); err != nil {
				t.Fatal(err)
			}

			type testRoute struct {
				ip      string
				shared  bool
				get     func() (net.Listener, error)
				payload string
			}
			routes := []testRoute{
				{"127.0.0.1", true, GetBridgeTcpListener, "TSTbridge"},
				{"127.0.0.1", true, GetWebManagerListener, "GET / HTTP/1.0\r\n\r\n"},
				{"::1", enableWS, GetHttpListener, "GET / HTTP/1.0\r\nHost: proxy.example\r\n\r\n"},
			}
			if enableWS {
				routes = append(routes, testRoute{"::1", true, GetBridgeWsListener, "GET /ws HTTP/1.0\r\nHost: bridge.example\r\n\r\n"})
			}
			var standalone net.Listener
			for _, route := range routes {
				l, err := route.get()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = l.Close() })
				if addr := l.Addr().(*net.TCPAddr); addr.Port != port || !addr.IP.Equal(net.ParseIP(route.ip)) {
					t.Fatalf("bound to %s, want %s:%d", addr, route.ip, port)
				}
				if _, shared := l.(*pmux.PortListener); shared != route.shared {
					t.Fatalf("listener on %s has type %T, want shared=%t", l.Addr(), l, route.shared)
				}
				if !route.shared {
					standalone = l
				}
				checkPortMuxPayload(t, l, route.payload)
			}

			if l, err := GetBridgeWssListener(); err == nil {
				_ = l.Close()
				t.Fatal("disabled WSS route obtained a listener on an occupied endpoint")
			}
			if err := ClosePortMux(); err != nil {
				t.Fatal(err)
			}
			if standalone != nil {
				checkPortMuxPayload(t, standalone, "GET /after-shutdown HTTP/1.0\r\n\r\n")
			}
			for _, route := range routes {
				if !route.shared {
					continue
				}
				l, err := route.get()
				if err != nil {
					t.Fatal(err)
				}
				_, err = acceptPortMuxConnection(t, l)
				if !errors.Is(err, net.ErrClosed) {
					t.Fatalf("late Accept on %s returned %v, want net.ErrClosed", l.Addr(), err)
				}
			}
		})
	}
}

func TestPortMuxRejectsWildcardOverlap(t *testing.T) {
	port := getAvailablePort(t)
	loadPortMuxConfig(t, fmt.Sprintf(`
bridge_port=%[1]d
bridge_ip=0.0.0.0
http_proxy_port=%[1]d
http_proxy_ip=127.0.0.1
web_port=%[1]d
web_ip=127.0.0.1
`, port))
	if err := StartPortMux(true, false, false, false); err == nil || !strings.Contains(err.Error(), "overlapping wildcard") {
		t.Fatalf("StartPortMux returned %v, want a wildcard overlap error", err)
	}
	// With the wildcard route disabled, the two explicit routes can share a socket.
	if err := StartPortMux(false, false, false, false); err != nil {
		t.Fatal(err)
	}
	l, err := GetWebManagerListener()
	if err != nil {
		t.Fatal(err)
	}
	if addr := l.Addr().(*net.TCPAddr); !addr.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("bound to %s, want 127.0.0.1", addr)
	}
}

func TestPortMuxRejectsInvalidListenIPs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		route   string
		setting string
		ip      string
		tcp     bool
	}{
		{"standalone bridge", "TCP bridge", "bridge_tcp_ip", "localhost", true},
		{"shared proxy", "HTTPS proxy", "http_proxy_ip", "127.0.0.256", true},
		{"IPv6 zone", "Web management", "web_ip", "fe80::1%lo0", true},
		{"disabled bridge", "", "bridge_tcp_ip", "localhost", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := getAvailablePort(t)
			config := fmt.Sprintf("bridge_port=%[1]d\nbridge_tcp_port=%[1]d\n", port)
			switch tc.setting {
			case "http_proxy_ip":
				config += fmt.Sprintf("https_proxy_port=%d\n", port)
			case "web_ip":
				config += fmt.Sprintf("web_port=%d\n", port)
			}
			loadPortMuxConfig(t, config+fmt.Sprintf("%s=%s\n", tc.setting, tc.ip))
			err := StartPortMux(tc.tcp, false, false, false)
			if !tc.tcp {
				if err != nil {
					t.Fatalf("invalid IP on disabled route prevented startup: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "invalid TCP listen IP") ||
				!strings.Contains(err.Error(), tc.ip) || !strings.Contains(err.Error(), tc.route) {
				t.Fatalf("StartPortMux returned %v, want invalid IP error for %s on %s", err, tc.ip, tc.route)
			}
		})
	}
}

func TestPortMuxRollsBackSharedSocketsOnBindError(t *testing.T) {
	requireIPv6Loopback(t)
	occupied, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = occupied.Close() })
	port := occupied.Addr().(*net.TCPAddr).Port
	loadPortMuxConfig(t, fmt.Sprintf(`
bridge_port=%[1]d
bridge_ip=127.0.0.1
web_port=%[1]d
web_ip=127.0.0.1
bridge_ws_port=%[1]d
bridge_ws_ip=::1
http_proxy_port=%[1]d
http_proxy_ip=::1
`, port))
	if err := StartPortMux(true, false, true, false); err == nil || !strings.Contains(err.Error(), occupied.Addr().String()) {
		t.Fatalf("StartPortMux returned %v, want bind error on %s", err, occupied.Addr())
	}
	if err := occupied.Close(); err != nil {
		t.Fatal(err)
	}
	if err := StartPortMux(true, false, true, false); err != nil {
		t.Fatalf("restart after a bind error: %v", err)
	}
}

func checkPortMuxPayload(t *testing.T, l net.Listener, payload string) {
	t.Helper()
	remote, err := net.DialTimeout("tcp", l.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = remote.Close() }()
	if _, err := io.WriteString(remote, payload); err != nil {
		t.Fatal(err)
	}
	c, err := acceptPortMuxConnection(t, l)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(c, got); err != nil || string(got) != payload {
		t.Fatalf("read %q, %v, want %q", got, err, payload)
	}
}

func acceptPortMuxConnection(t *testing.T, l net.Listener) (net.Conn, error) {
	t.Helper()
	type result struct {
		c   net.Conn
		err error
	}
	done := make(chan result, 1)
	go func() {
		c, err := l.Accept()
		done <- result{c, err}
	}()
	select {
	case r := <-done:
		if r.c != nil {
			t.Cleanup(func() { _ = r.c.Close() })
		}
		return r.c, r.err
	case <-time.After(time.Second):
		_ = l.Close()
		t.Fatalf("Accept on %s timed out", l.Addr())
		return nil, nil
	}
}
