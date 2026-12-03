package connection

import (
	"fmt"
	"net"
	"strings"
	"testing"

	beego "github.com/beego/beego/v2/server/web"
)

func loadSharedRoutesTestConfig(t *testing.T, port int, config string) {
	t.Helper()
	previousConfig := beego.AppConfig
	t.Cleanup(func() {
		beego.AppConfig = previousConfig
		InitConnectionService()
	})
	loadPortMuxConfig(t, fmt.Sprintf("bridge_port=%d\n", port)+config)
}

func TestStartPortMuxRejectsUnsupportedSharedRoutesBeforeBind(t *testing.T) {
	occupied, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = occupied.Close() })
	port := occupied.Addr().(*net.TCPAddr).Port

	for _, tt := range []struct {
		name, config, want string
	}{
		{"WSS and raw TLS", "bridge_wss_port=%[1]d\nbridge_tls_port=%[1]d\n", "raw TLS bridge (bridge_tls_port)"},
		{"WSS and HTTPS proxy", "bridge_wss_port=%[1]d\nhttps_proxy_port=%[1]d\n", "HTTPS proxy (https_proxy_port)"},
		{"management HTTPS and TCP", "web_open_ssl=true\nweb_port=%[1]d\nbridge_tcp_port=%[1]d\n", "management HTTPS (web_open_ssl=true)"},
		{"management HTTPS and HTTP proxy", "web_open_ssl=true\nweb_port=%[1]d\nhttp_proxy_port=%[1]d\n", "management HTTPS (web_open_ssl=true)"},
		{"management HTTPS and HTTPS proxy", "web_open_ssl=true\nweb_port=%[1]d\nhttps_proxy_port=%[1]d\n", "management HTTPS (web_open_ssl=true)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			loadSharedRoutesTestConfig(t, port, fmt.Sprintf(tt.config, port))
			err := StartPortMux(BridgeTcpPort != 0, BridgeTlsPort != 0, BridgeWsPort != 0, BridgeWssPort != 0)
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), fmt.Sprint(port)) {
				t.Fatalf("StartPortMux() = %v, want %q for port %d before a bind error", err, tt.want, port)
			}
		})
	}

	t.Run("later binding checked before earlier socket binds", func(t *testing.T) {
		requireIPv6Loopback(t)
		loadSharedRoutesTestConfig(t, port, fmt.Sprintf(`
bridge_tcp_ip=127.0.0.1
bridge_tcp_port=%[1]d
http_proxy_ip=127.0.0.1
http_proxy_port=%[1]d
bridge_tls_ip=::1
bridge_tls_port=%[1]d
bridge_wss_ip=::1
bridge_wss_port=%[1]d
`, port))
		err := StartPortMux(true, true, false, true)
		addr := fmt.Sprintf("[::1]:%d", port)
		if err == nil || !strings.Contains(err.Error(), "raw TLS bridge (bridge_tls_port)") || !strings.Contains(err.Error(), addr) {
			t.Fatalf("StartPortMux() = %v, want the WSS/TLS conflict on %s before binding IPv4", err, addr)
		}
	})
}

func TestStartPortMuxAllowsSupportedSharedRoutes(t *testing.T) {
	for _, tt := range []struct {
		name, config string
		tls          bool
	}{
		{"WSS with plaintext routes and disabled TLS", "bridge_wss_port=%[1]d\nbridge_tcp_port=%[1]d\nbridge_tls_port=%[1]d\nweb_port=%[1]d\n", false},
		{"raw TLS and HTTPS proxy", "bridge_tls_port=%[1]d\nhttps_proxy_port=%[1]d\n", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			port := getAvailablePort(t)
			loadSharedRoutesTestConfig(t, port, fmt.Sprintf(tt.config, port))
			if err := StartPortMux(BridgeTcpPort != 0, tt.tls, false, BridgeWssPort != 0); err != nil {
				t.Fatalf("StartPortMux() = %v", err)
			}
		})
	}

	t.Run("dedicated management HTTPS", func(t *testing.T) {
		port := getAvailablePort(t)
		loadSharedRoutesTestConfig(t, port, fmt.Sprintf("web_open_ssl=true\nweb_port=%d\n", port))
		if err := StartPortMux(false, false, false, false); err != nil {
			t.Fatalf("StartPortMux() = %v", err)
		}
		listener, err := GetWebManagerListener()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		if addr := listener.Addr(); addr == nil || addr.(*net.TCPAddr).Port != port {
			t.Fatalf("management listener address = %v, want TCP port %d", addr, port)
		}
	})
}

func TestStartPortMuxAllowsTLSRoutesOnDistinctListenIPs(t *testing.T) {
	requireIPv6Loopback(t)
	port := getAvailablePort(t)
	loadSharedRoutesTestConfig(t, port, fmt.Sprintf(`
bridge_ip=127.0.0.1
bridge_tcp_port=%[1]d
bridge_wss_port=%[1]d
bridge_tls_ip=::1
bridge_tls_port=%[1]d
http_proxy_ip=::1
https_proxy_port=%[1]d
`, port))
	if err := StartPortMux(true, true, false, true); err != nil {
		t.Fatalf("StartPortMux() = %v", err)
	}
	for _, route := range []struct {
		ip  string
		get func() (net.Listener, error)
	}{
		{"127.0.0.1", GetBridgeWssListener},
		{"::1", GetBridgeTlsListener},
		{"::1", GetHttpsListener},
	} {
		listener, err := route.get()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		if addr := listener.Addr().(*net.TCPAddr); addr.Port != port || !addr.IP.Equal(net.ParseIP(route.ip)) {
			t.Fatalf("bound to %s, want IP %s and port %d", addr, route.ip, port)
		}
	}
}
