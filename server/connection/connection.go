package connection

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/mcmy/nps2/lib/logs"
	"github.com/mcmy/nps2/lib/mux"
	"github.com/mcmy/nps2/lib/pmux"
)

type muxRoute int

const (
	bridgeTCPRoute muxRoute = iota
	bridgeTLSRoute
	bridgeWSRoute
	bridgeWSSRoute
	httpRoute
	httpsRoute
	webRoute
	routeCount
)

type muxBinding struct {
	ip  string
	mux *pmux.PortMux
}

var sharedListeners struct {
	sync.Mutex
	muxes  []*pmux.PortMux
	routes [routeCount]muxBinding
	port   int
	closed bool
}
var BridgeIp string
var BridgeHost string
var BridgeTcpIp string
var BridgeKcpIp string
var BridgeQuicIp string
var BridgeTlsIp string
var BridgeWsIp string
var BridgeWssIp string
var BridgePort int
var BridgeTcpPort int
var BridgeKcpPort int
var BridgeQuicPort int
var BridgeTlsPort int
var BridgeWsPort int
var BridgeWssPort int
var BridgePath string
var BridgeTrustedIps string
var BridgeRealIpHeader string
var HttpIp string
var HttpPort int
var HttpsPort int
var Http3Port int
var WebIp string
var WebPort int
var P2pIp string
var P2pPort int
var QuicAlpn []string
var QuicKeepAliveSec int
var QuicIdleTimeoutSec int
var QuicMaxStreams int64
var MuxPingIntervalSec int

func InitConnectionService() {
	BridgeIp = beego.AppConfig.DefaultString("bridge_ip", beego.AppConfig.DefaultString("bridge_tcp_ip", "0.0.0.0"))
	BridgeHost = beego.AppConfig.DefaultString("bridge_host", "")
	BridgeTcpIp = beego.AppConfig.DefaultString("bridge_tcp_ip", BridgeIp)
	BridgeKcpIp = beego.AppConfig.DefaultString("bridge_kcp_ip", BridgeIp)
	BridgeQuicIp = beego.AppConfig.DefaultString("bridge_quic_ip", BridgeIp)
	BridgeTlsIp = beego.AppConfig.DefaultString("bridge_tls_ip", BridgeIp)
	BridgeWsIp = beego.AppConfig.DefaultString("bridge_ws_ip", BridgeIp)
	BridgeWssIp = beego.AppConfig.DefaultString("bridge_wss_ip", BridgeIp)
	BridgePort = beego.AppConfig.DefaultInt("bridge_port", beego.AppConfig.DefaultInt("bridge_tcp_port", 0))
	BridgeTcpPort = beego.AppConfig.DefaultInt("bridge_tcp_port", BridgePort)
	BridgeKcpPort = beego.AppConfig.DefaultInt("bridge_kcp_port", BridgePort)
	BridgeQuicPort = beego.AppConfig.DefaultInt("bridge_quic_port", 0)
	BridgeTlsPort = beego.AppConfig.DefaultInt("bridge_tls_port", beego.AppConfig.DefaultInt("tls_bridge_port", 0))
	BridgeWsPort = beego.AppConfig.DefaultInt("bridge_ws_port", 0)
	BridgeWssPort = beego.AppConfig.DefaultInt("bridge_wss_port", 0)
	BridgePath = beego.AppConfig.DefaultString("bridge_path", "/ws")
	BridgeTrustedIps = beego.AppConfig.DefaultString("bridge_trusted_ips", "")
	BridgeRealIpHeader = beego.AppConfig.DefaultString("bridge_real_ip_header", "")
	HttpIp = beego.AppConfig.DefaultString("http_proxy_ip", "0.0.0.0")
	HttpPort = beego.AppConfig.DefaultInt("http_proxy_port", 0)
	HttpsPort = beego.AppConfig.DefaultInt("https_proxy_port", 0)
	Http3Port = beego.AppConfig.DefaultInt("http3_proxy_port", HttpsPort)
	WebIp = beego.AppConfig.DefaultString("web_ip", "0.0.0.0")
	WebPort = beego.AppConfig.DefaultInt("web_port", 0)
	P2pIp = beego.AppConfig.DefaultString("p2p_ip", "0.0.0.0")
	P2pPort = beego.AppConfig.DefaultInt("p2p_port", 0)
	quicAlpnList := beego.AppConfig.DefaultString("quic_alpn", "nps")
	QuicAlpn = strings.Split(quicAlpnList, ",")
	QuicKeepAliveSec = beego.AppConfig.DefaultInt("quic_keep_alive_period", 10)
	QuicIdleTimeoutSec = beego.AppConfig.DefaultInt("quic_max_idle_timeout", 30)
	QuicMaxStreams = beego.AppConfig.DefaultInt64("quic_max_incoming_streams", 100000)
	MuxPingIntervalSec = beego.AppConfig.DefaultInt("mux_ping_interval", 5)
	mux.PingInterval = time.Duration(MuxPingIntervalSec) * time.Second
}

// StartPortMux registers all enabled routes before accepting connections.
func StartPortMux(tcp, tls, ws, wss bool) error {
	sharedListeners.Lock()
	defer sharedListeners.Unlock()
	if len(sharedListeners.muxes) > 0 && !sharedListeners.closed {
		return fmt.Errorf("shared listeners are already started on port %d", sharedListeners.port)
	}

	port := BridgePort
	routes := [routeCount]struct {
		enabled bool
		port    int
		ip      string
		name    string
		get     func(*pmux.PortMux) net.Listener
	}{
		bridgeTCPRoute: {tcp, BridgeTcpPort, BridgeTcpIp, "TCP bridge", (*pmux.PortMux).GetClientListener},
		bridgeTLSRoute: {tls, BridgeTlsPort, BridgeTlsIp, "TLS bridge", (*pmux.PortMux).GetClientTlsListener},
		bridgeWSRoute:  {ws, BridgeWsPort, BridgeWsIp, "WS bridge", (*pmux.PortMux).GetClientWsListener},
		bridgeWSSRoute: {wss, BridgeWssPort, BridgeWssIp, "WSS bridge", (*pmux.PortMux).GetClientWssListener},
		httpRoute:      {true, HttpPort, HttpIp, "HTTP proxy", (*pmux.PortMux).GetHttpListener},
		httpsRoute:     {true, HttpsPort, HttpIp, "HTTPS proxy", (*pmux.PortMux).GetHttpsListener},
		webRoute:       {true, WebPort, WebIp, "Web management", (*pmux.PortMux).GetManagerListener},
	}
	groups := make(map[string][]muxRoute)
	for id, route := range routes {
		if route.enabled && port != 0 && route.port == port {
			ip, valid := effectiveListenIP(route.ip)
			if !valid {
				return fmt.Errorf("invalid TCP listen IP %q for %s on port %d (expected an IP literal without a zone)", route.ip, route.name, port)
			}
			groups[ip] = append(groups[ip], muxRoute(id))
		}
	}
	ips := slices.Sorted(maps.Keys(groups))
	if len(groups) > 1 && len(groups[wildcardListenIP]) > 0 {
		return fmt.Errorf("overlapping wildcard and specific TCP listen IPs on port %d: %s", port, strings.Join(ips, ", "))
	}
	managerHTTPS := beego.AppConfig.DefaultBool("web_open_ssl", false)
	for _, ip := range ips {
		if err := validateSharedRoutes(groups[ip], managerHTTPS); err != nil {
			addr := net.TCPAddr{IP: net.ParseIP(ip), Port: port}
			return fmt.Errorf("invalid shared listener configuration on %s: %w", addr.String(), err)
		}
	}

	var muxes []*pmux.PortMux
	var bindings [routeCount]muxBinding
	managerHost := beego.AppConfig.DefaultString("web_host", "")
	for _, ip := range ips {
		group := groups[ip]
		if len(group) < 2 {
			continue
		}
		addr := net.TCPAddr{IP: net.ParseIP(ip), Port: port}
		p, err := pmux.ListenTCP(addr, managerHost, BridgeHost, func(p *pmux.PortMux) {
			for _, id := range group {
				routes[id].get(p)
			}
		})
		if err != nil {
			return errors.Join(fmt.Errorf("start shared listener on %s: %w", addr.String(), err), closeMuxes(muxes))
		}
		muxes = append(muxes, p)
		for _, id := range group {
			bindings[id] = muxBinding{ip: ip, mux: p}
		}
	}
	sharedListeners.muxes = muxes
	sharedListeners.routes = bindings
	sharedListeners.port = port
	sharedListeners.closed = false
	return nil
}

const wildcardListenIP = "0.0.0.0"

func effectiveListenIP(ip string) (string, bool) {
	if ip == "" {
		return wildcardListenIP, true
	}
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return "", false
	}
	// Both unspecified IP literals request a wildcard socket with "tcp".
	if parsed.IsUnspecified() {
		return wildcardListenIP, true
	}
	return parsed.String(), true
}

// ClosePortMux closes all shared sockets and releases connections awaiting dispatch.
func ClosePortMux() error {
	sharedListeners.Lock()
	defer sharedListeners.Unlock()
	if sharedListeners.closed {
		return nil
	}
	// Keep closed bindings so a late getter cannot reopen a shared socket.
	sharedListeners.closed = true
	return closeMuxes(sharedListeners.muxes)
}

func closeMuxes(muxes []*pmux.PortMux) error {
	var closeErr error
	for _, p := range muxes {
		if err := p.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			closeErr = errors.Join(closeErr, err)
		}
	}
	return closeErr
}

func getPortMux(route muxRoute, ip string, port int) *pmux.PortMux {
	sharedListeners.Lock()
	defer sharedListeners.Unlock()
	binding := sharedListeners.routes[route]
	if binding.mux == nil || port != sharedListeners.port {
		return nil
	}
	if effective, valid := effectiveListenIP(ip); valid && effective == binding.ip {
		return binding.mux
	}
	return nil
}

func GetBridgeTcpListener() (net.Listener, error) {
	logs.Info("server start, the bridge type is tcp, the bridge port is %d", BridgeTcpPort)
	if BridgeTcpPort <= 0 || BridgeTcpPort > 65535 {
		return nil, fmt.Errorf("invalid tcp bridge port %d", BridgeTcpPort)
	}
	if pMux := getPortMux(bridgeTCPRoute, BridgeTcpIp, BridgeTcpPort); pMux != nil {
		return pMux.GetClientListener(), nil
	}
	return net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP(BridgeTcpIp), Port: BridgeTcpPort})
}

func GetBridgeTlsListener() (net.Listener, error) {
	logs.Info("server start, the bridge type is tls, the bridge port is %d", BridgeTlsPort)
	if BridgeTlsPort <= 0 || BridgeTlsPort > 65535 {
		return nil, fmt.Errorf("invalid tls bridge port %d", BridgeTlsPort)
	}
	if pMux := getPortMux(bridgeTLSRoute, BridgeTlsIp, BridgeTlsPort); pMux != nil {
		return pMux.GetClientTlsListener(), nil
	}
	return net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP(BridgeTlsIp), Port: BridgeTlsPort})
}

func GetBridgeWsListener() (net.Listener, error) {
	logs.Info("server start, the bridge type is ws, the bridge port is %d, the bridge path is %s", BridgeWsPort, BridgePath)
	if BridgeWsPort <= 0 || BridgeWsPort > 65535 {
		return nil, fmt.Errorf("invalid ws bridge port %d", BridgeWsPort)
	}
	if pMux := getPortMux(bridgeWSRoute, BridgeWsIp, BridgeWsPort); pMux != nil {
		return pMux.GetClientWsListener(), nil
	}
	return net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP(BridgeWsIp), Port: BridgeWsPort})
}

func GetBridgeWssListener() (net.Listener, error) {
	logs.Info("server start, the bridge type is wss, the bridge port is %d, the bridge path is %s", BridgeWssPort, BridgePath)
	if BridgeWssPort <= 0 || BridgeWssPort > 65535 {
		return nil, fmt.Errorf("invalid wss bridge port %d", BridgeWssPort)
	}
	if pMux := getPortMux(bridgeWSSRoute, BridgeWssIp, BridgeWssPort); pMux != nil {
		return pMux.GetClientWssListener(), nil
	}
	return net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP(BridgeWssIp), Port: BridgeWssPort})
}

func GetHttpListener() (net.Listener, error) {
	if pMux := getPortMux(httpRoute, HttpIp, HttpPort); pMux != nil {
		logs.Info("start http listener, port is %d", BridgePort)
		return pMux.GetHttpListener(), nil
	}
	logs.Info("start http listener, port is %d", HttpPort)
	return getTcpListener(HttpIp, HttpPort)
}

func GetHttpsListener() (net.Listener, error) {
	if pMux := getPortMux(httpsRoute, HttpIp, HttpsPort); pMux != nil {
		logs.Info("start https listener, port is %d", BridgePort)
		return pMux.GetHttpsListener(), nil
	}
	logs.Info("start https listener, port is %d", HttpsPort)
	return getTcpListener(HttpIp, HttpsPort)
}

func GetWebManagerListener() (net.Listener, error) {
	if pMux := getPortMux(webRoute, WebIp, WebPort); pMux != nil {
		logs.Info("Web management start, access port is %d", BridgePort)
		return pMux.GetManagerListener(), nil
	}
	logs.Info("web management start, access port is %d", WebPort)
	return getTcpListener(WebIp, WebPort)
}

func getTcpListener(ip string, port int) (net.Listener, error) {
	if port <= 0 || port > 65535 {
		return nil, fmt.Errorf("invalid tcp port %d", port)
	}
	if ip == "" {
		ip = "0.0.0.0"
	}
	return net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP(ip), Port: port})
}
