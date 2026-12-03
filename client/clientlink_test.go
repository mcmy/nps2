package client

import (
	"net"
	"strings"
	"testing"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/rate"
)

func TestClientLinkTCPBuffers(t *testing.T) {
	for _, tc := range []struct {
		host        string
		limits      []int64
		want, chunk int
	}{
		{"127.0.0.1", []int64{0, 8 << 20, 256 << 10}, 20968, 2097},
		{"::1", []int64{1024}, 16 << 10, 8},
		{"127.0.0.1", []int64{1 << 20}, 83884, 8388},
		{"127.0.0.1", []int64{1<<20 + 1}, 0, 0},
		{"127.0.0.1", nil, 0, 0},
		{"::1", []int64{8 << 20}, 0, 0},
		{"0.0.0.0", []int64{256 << 10}, 0, 0},
		{"::", []int64{256 << 10}, 0, 0},
		{"192.0.2.1", []int64{256 << 10}, 0, 0},
	} {
		var budgets []rate.Budget
		for _, limit := range tc.limits {
			budgets = append(budgets, rate.Budget{Key: "test", BytesPerSecond: limit})
		}
		if got, chunk := clientLinkTCPBuffers(net.ParseIP(tc.host), budgets); got != tc.want || chunk != tc.chunk {
			t.Errorf("buffers(%s, %v) = (%d, %d), want (%d, %d)", tc.host, tc.limits, got, chunk, tc.want, tc.chunk)
		}
	}
	if got, chunk := clientLinkTCPBuffers(net.IPv4(127, 0, 0, 1), []rate.Budget{{BytesPerSecond: 1}}); got != 0 || chunk != 0 {
		t.Errorf("buffer for a budget without a key = (%d, %d), want zero sizes", got, chunk)
	}
}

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
