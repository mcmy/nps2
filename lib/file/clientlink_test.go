package file

import (
	"errors"
	"testing"
)

func TestClientLinkRouteCycle(t *testing.T) {
	db := DbUtils{JsonDb: &JsonDb{}}
	rule := func(id, source, target int, ip, protocol string) *Tunnel {
		return &Tunnel{Id: id, Client: &Client{Id: source}, TargetClientId: target,
			Port: 8000, TargetPort: 8000, Mode: ModeClientLink, ServerIp: ip, LinkProtocol: protocol, Status: true}
	}
	a := rule(1, 1, 2, "0.0.0.0", "all")
	b := rule(2, 2, 3, "127.0.0.1", "tcp")
	c := rule(3, 3, 1, "127.0.0.1", "tcp")
	// Omitted target ports on both existing and newly enabled rules still form a cycle.
	a.TargetPort, c.TargetPort = 0, 0
	db.JsonDb.Tasks.Store(a.Id, a)
	db.JsonDb.Tasks.Store(b.Id, b)
	if db.CheckClientLinkRoute(c) == nil {
		t.Fatal("accepted a three-client TCP forwarding loop")
	}
	c.LinkProtocol = "udp"
	if err := db.CheckClientLinkRoute(c); err != nil {
		t.Fatal(err)
	}
	c.LinkProtocol = "tcp"
	b.ServerIp = "192.0.2.10"
	if err := db.CheckClientLinkRoute(c); err != nil {
		t.Fatal(err)
	}
}

func TestClientLinkTargetPortFollowsListenerUnlessSet(t *testing.T) {
	rule := Tunnel{Client: &Client{Id: 1}, TargetClientId: 2, Mode: ModeClientLink,
		ServerIp: "127.0.0.1", LinkProtocol: "all", Port: 8000}
	if err := rule.ValidateClientLink(); err != nil {
		t.Fatal(err)
	}
	for _, listener := range []int{8000, 9000} {
		rule.Port = listener
		if got := rule.ClientLinkTargetPort(); got != listener {
			t.Fatalf("inherited port = %d, want %d", got, listener)
		}
	}
	rule.TargetPort = 8000
	if got := rule.ClientLinkTargetPort(); got != 8000 {
		t.Fatalf("explicit port = %d, want 8000", got)
	}
}

func TestClientLinkRouteUsesLoopbackNetwork(t *testing.T) {
	rule := &Tunnel{Client: &Client{Id: 1}, TargetClientId: 2, Mode: ModeClientLink,
		ServerIp: "127.0.0.1", Port: 8000, LinkProtocol: "all"}
	check := func(targetNetwork string) error {
		return CheckClientLinkRoute(NewClientLinkRoute(rule, "same network", targetNetwork), nil)
	}
	for _, ip := range []string{"127.0.0.1", "0.0.0.0"} {
		rule.ServerIp = ip
		if err := check("same network"); !errors.Is(err, ErrClientLinkRouteCycle) {
			t.Fatalf("listener on %s with inherited target port: got %v, want cycle", ip, err)
		}
	}
	rule.ServerIp = "127.0.0.2"
	if err := check("same network"); err != nil {
		t.Fatalf("listener on another loopback address: %v", err)
	}
	rule.ServerIp = "127.0.0.1"
	rule.TargetPort = 9000
	if err := check("same network"); err != nil {
		t.Fatalf("same network with different target port: %v", err)
	}
	rule.TargetPort = 0
	if err := check("isolated network"); err != nil {
		t.Fatalf("different loopback networks with inherited target port: %v", err)
	}
}
