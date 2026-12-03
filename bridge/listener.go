package bridge

import (
	"crypto/tls"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/crypt"
	"github.com/mcmy/nps2/lib/logs"
	"github.com/mcmy/nps2/server/connection"
	"github.com/quic-go/quic-go"
)

func (s *Bridge) StartTunnel() error {
	routes := []struct {
		name    string
		enabled bool
		listen  func() (net.Listener, error)
		virtual **conn.VirtualListener
	}{
		{"TCP", ServerTcpEnable, connection.GetBridgeTcpListener, &s.VirtualTcpListener},
		{"TLS", ServerTlsEnable, connection.GetBridgeTlsListener, &s.VirtualTlsListener},
		{"WS", ServerWsEnable, connection.GetBridgeWsListener, &s.VirtualWsListener},
		{"WSS", ServerWssEnable, connection.GetBridgeWssListener, &s.VirtualWssListener},
	}
	listeners := make([]net.Listener, len(routes))
	for i, route := range routes {
		if !route.enabled {
			continue
		}
		listener, err := route.listen()
		if err != nil {
			for _, bound := range listeners[:i] {
				if bound != nil {
					_ = bound.Close()
				}
			}
			return fmt.Errorf("%s bridge listener: %w", route.name, err)
		}
		listeners[i] = listener
	}

	for i, route := range routes {
		var addr net.Addr
		if listeners[i] != nil {
			addr = listeners[i].Addr()
		}
		*route.virtual = conn.NewVirtualListener(addr)
	}
	go s.ping()
	go conn.Accept(s.VirtualTcpListener, func(c net.Conn) {
		s.CliProcess(conn.NewConn(c), common.CONN_TCP)
	})
	go conn.Accept(s.VirtualTlsListener, func(c net.Conn) {
		s.CliProcess(conn.NewConn(tls.Server(c, &tls.Config{Certificates: []tls.Certificate{crypt.GetCert()}})), common.CONN_TLS)
	})
	wsLn := conn.NewWSListener(s.VirtualWsListener, connection.BridgePath, connection.BridgeTrustedIps, connection.BridgeRealIpHeader)
	go conn.Accept(wsLn, func(c net.Conn) {
		s.CliProcess(conn.NewConn(c), common.CONN_WS)
	})
	wssLn := conn.NewWSSListener(s.VirtualWssListener, connection.BridgePath, crypt.GetCert(), connection.BridgeTrustedIps, connection.BridgeRealIpHeader)
	go conn.Accept(wssLn, func(c net.Conn) {
		s.CliProcess(conn.NewConn(c), common.CONN_WSS)
	})
	for i, listener := range listeners {
		if listener != nil {
			go conn.Accept(listener, (*routes[i].virtual).ServeVirtual)
		}
	}
	// kcp
	if ServerKcpEnable {
		logs.Info("Server start, the bridge type is kcp, the bridge port is %d", connection.BridgeKcpPort)
		go func() {
			//bridgeKcp := *s
			//bridgeKcp.tunnelType = "kcp"
			err := conn.NewKcpListenerAndProcess(common.BuildAddress(connection.BridgeKcpIp, strconv.Itoa(connection.BridgeKcpPort)), func(c net.Conn) {
				s.CliProcess(conn.NewConn(c), "kcp")
			})
			if err != nil {
				logs.Error("KCP listener error: %v", err)
			}
		}()
	}

	// quic
	if ServerQuicEnable {
		logs.Info("Server start, the bridge type is quic, the bridge port is %d", connection.BridgeQuicPort)

		quicConfig := &quic.Config{
			KeepAlivePeriod:    time.Duration(connection.QuicKeepAliveSec) * time.Second,
			MaxIdleTimeout:     time.Duration(connection.QuicIdleTimeoutSec) * time.Second,
			MaxIncomingStreams: connection.QuicMaxStreams,
		}
		go func() {
			tlsCfg := &tls.Config{
				Certificates: []tls.Certificate{crypt.GetCert()},
			}
			tlsCfg.NextProtos = connection.QuicAlpn
			addr := common.BuildAddress(connection.BridgeQuicIp, strconv.Itoa(connection.BridgeQuicPort))
			err := conn.NewQuicListenerAndProcess(addr, tlsCfg, quicConfig, func(c net.Conn) {
				s.CliProcess(conn.NewConn(c), "quic")
			})
			if err != nil {
				logs.Error("QUIC listener error: %v", err)
			}
		}()
	}

	return nil
}
