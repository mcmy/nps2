package proxy

import (
	"errors"
	"net"
	"strconv"
	"testing"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/file"
)

func TestNewPortRangeServiceBuildsPairedTCPListeners(t *testing.T) {
	parent := &file.Tunnel{
		Id:        42,
		Mode:      "tcp",
		Ports:     "7000-7001",
		Client:    &file.Client{},
		Flow:      &file.Flow{},
		Target:    &file.Target{TargetStr: "8000-8001", ProxyProtocol: 1},
		RateLimit: 64,
	}
	mappings := []common.TunnelPortMapping{
		{ServerPort: 7000, Target: "8000"},
		{ServerPort: 7001, Target: "8001"},
	}

	group := NewPortRangeService(nil, parent, mappings, false)
	if len(group.services) != 2 {
		t.Fatalf("got %d child services, want 2", len(group.services))
	}
	for i, raw := range group.services {
		service, ok := raw.(*TunnelModeServer)
		if !ok {
			t.Fatalf("child %d has type %T, want *TunnelModeServer", i, raw)
		}
		if service.Task.Port != mappings[i].ServerPort || service.Task.Target.TargetStr != mappings[i].Target {
			t.Fatalf("child %d maps %d -> %q, want %d -> %q", i, service.Task.Port, service.Task.Target.TargetStr, mappings[i].ServerPort, mappings[i].Target)
		}
		if service.Task.Flow != parent.Flow || service.Task.RangeParent != parent {
			t.Fatalf("child %d does not share its parent accounting", i)
		}
	}
}

func TestNewPortRangeServiceBuildsUDPListeners(t *testing.T) {
	parent := &file.Tunnel{Mode: "udp", Client: &file.Client{}, Flow: &file.Flow{}, Target: &file.Target{}}
	group := NewPortRangeService(nil, parent, []common.TunnelPortMapping{{ServerPort: 5353, Target: "53"}}, false)
	if len(group.services) != 1 {
		t.Fatalf("got %d child services, want 1", len(group.services))
	}
	if _, ok := group.services[0].(*UdpModeServer); !ok {
		t.Fatalf("child has type %T, want *UdpModeServer", group.services[0])
	}
}

func TestPortRangePrepareBindsAndCloseReleasesAllPorts(t *testing.T) {
	ports := reserveFreeTCPPorts(t, 2)
	parent := rangeTestParent("tcp")
	group := NewPortRangeService(nil, parent, []common.TunnelPortMapping{
		{ServerPort: ports[0], Target: "8000"},
		{ServerPort: ports[1], Target: "8001"},
	}, false)
	if err := group.Prepare(); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	for _, port := range ports {
		if listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port))); err == nil {
			_ = listener.Close()
			t.Fatalf("port %d was not bound by Prepare()", port)
		}
	}
	if err := group.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	for _, port := range ports {
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			t.Fatalf("port %d was not released by Close(): %v", port, err)
		}
		_ = listener.Close()
	}
}

func TestPortRangePrepareFailureReleasesEarlierListeners(t *testing.T) {
	firstPort := reserveFreeTCPPorts(t, 1)[0]
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	occupiedPort := occupied.Addr().(*net.TCPAddr).Port

	group := NewPortRangeService(nil, rangeTestParent("tcp"), []common.TunnelPortMapping{
		{ServerPort: firstPort, Target: "8000"},
		{ServerPort: occupiedPort, Target: "8001"},
	}, false)
	if err := group.Prepare(); err == nil {
		t.Fatal("Prepare() succeeded with an occupied port")
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(firstPort)))
	if err != nil {
		t.Fatalf("earlier port %d was leaked after Prepare() failure: %v", firstPort, err)
	}
	_ = listener.Close()
}

func TestPortRangeCloseBeforePreparePreventsLaterBinding(t *testing.T) {
	port := reserveFreeTCPPorts(t, 1)[0]
	group := NewPortRangeService(nil, rangeTestParent("tcp"), []common.TunnelPortMapping{{ServerPort: port, Target: "8000"}}, false)
	if err := group.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := group.Prepare(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Prepare() error = %v, want net.ErrClosed", err)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("port %d was unexpectedly bound: %v", port, err)
	}
	_ = listener.Close()
}

func TestUDPPortRangePrepareBindsAndCloseReleasesPort(t *testing.T) {
	probe, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	_ = probe.Close()

	group := NewPortRangeService(nil, rangeTestParent("udp"), []common.TunnelPortMapping{{ServerPort: port, Target: "8000"}}, false)
	if err := group.Prepare(); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	if second, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: port}); err == nil {
		_ = second.Close()
		t.Fatalf("UDP port %d was not bound by Prepare()", port)
	}
	if err := group.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	reopened, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: port})
	if err != nil {
		t.Fatalf("UDP port %d was not released by Close(): %v", port, err)
	}
	_ = reopened.Close()
}

func rangeTestParent(mode string) *file.Tunnel {
	return &file.Tunnel{
		Mode:     mode,
		ServerIp: "127.0.0.1",
		Client:   &file.Client{},
		Flow:     &file.Flow{},
		Target:   &file.Target{},
	}
}

func reserveFreeTCPPorts(t *testing.T, count int) []int {
	t.Helper()
	listeners := make([]net.Listener, 0, count)
	ports := make([]int, 0, count)
	for range count {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, listener)
		ports = append(ports, listener.Addr().(*net.TCPAddr).Port)
	}
	for _, listener := range listeners {
		_ = listener.Close()
	}
	return ports
}
