package client

import (
	"net"
	"strings"
	"testing"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/rate"
)

func TestClientLinkAllBindFailureReleasesTCP(t *testing.T) {
	occupied, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

	req := conn.ClientLinkListener{
		Token:    strings.Repeat("a", 64),
		Port:     occupied.LocalAddr().(*net.UDPAddr).Port,
		Protocol: common.CONN_ALL,
	}
	tcp, udp, err := listenClientLink(req)
	if tcp != nil {
		defer tcp.Close()
	}
	if udp != nil {
		defer udp.Close()
	}
	if err == nil || tcp != nil || udp != nil {
		t.Fatalf("listenClientLink = %v, %v, %v, want bind error", tcp, udp, err)
	}

	req.Protocol = common.CONN_TCP
	tcp, _, err = listenClientLink(req)
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	if ip := tcp.Addr().(*net.TCPAddr).IP; !ip.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("default bind address = %s, want 127.0.0.1", ip)
	}
}

func TestClientLinkKeepsOnlyFixedLegacyIngressBudgets(t *testing.T) {
	task := rate.Budget{Key: "link/8/shared", BytesPerSecond: 256 << 10}
	policy := []rate.Budget{
		{Key: "client/7", BytesPerSecond: 1 << 10},
		{Key: "client/9", BytesPerSecond: 64 << 10},
		task,
	}
	if got := clientLinkTaskIngress(policy); len(got) != 1 || got[0] != task {
		t.Fatalf("legacy ingress policy = %+v, want %+v", got, task)
	}
}
