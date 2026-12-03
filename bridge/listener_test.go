package bridge

import (
	"net"
	"strings"
	"testing"

	"github.com/mcmy/nps2/server/connection"
)

func TestStartTunnelRollsBackOnTLSBindFailure(t *testing.T) {
	listen := func() net.Listener {
		t.Helper()
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	occupied := listen()
	defer occupied.Close()
	free := listen()
	addr := free.Addr().String()
	tcpPort, tlsPort := connection.BridgeTcpPort, connection.BridgeTlsPort
	tcpIP, tlsIP := connection.BridgeTcpIp, connection.BridgeTlsIp
	tcpEnabled, tlsEnabled := ServerTcpEnable, ServerTlsEnable
	t.Cleanup(func() {
		connection.BridgeTcpPort, connection.BridgeTlsPort = tcpPort, tlsPort
		connection.BridgeTcpIp, connection.BridgeTlsIp = tcpIP, tlsIP
		ServerTcpEnable, ServerTlsEnable = tcpEnabled, tlsEnabled
	})
	connection.BridgeTcpPort = free.Addr().(*net.TCPAddr).Port
	connection.BridgeTlsPort = occupied.Addr().(*net.TCPAddr).Port
	connection.BridgeTcpIp, connection.BridgeTlsIp = "127.0.0.1", "127.0.0.1"
	ServerTcpEnable, ServerTlsEnable = true, true
	if err := free.Close(); err != nil {
		t.Fatal(err)
	}
	if err := new(Bridge).StartTunnel(); err == nil || !strings.Contains(err.Error(), "TLS bridge listener") {
		t.Fatalf("StartTunnel() = %v, want TLS bind error", err)
	}
	reopened, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatalf("TCP bridge socket still in use: %v", err)
	}
	reopened.Close()
}
