package bridge

import (
	"errors"
	"testing"

	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/file"
)

func TestClientLinkRouteReservationsPreventConcurrentCycle(t *testing.T) {
	var b Bridge
	networkA := &clientLinkSession{network: conn.ClientLinkNetworkID{1}}
	networkB := &clientLinkSession{network: conn.ClientLinkNetworkID{2}}
	// All four client records are different. The shared networks create the
	// cycle even though the routes do not overlap at the client ID level.
	newLease := func(id, source, target int, token string, from, to *clientLinkSession) *clientLinkLease {
		rule := &file.Tunnel{Id: id, Client: &file.Client{Id: source}, TargetClientId: target,
			Mode: file.ModeClientLink, ServerIp: "0.0.0.0", Port: 8000, LinkProtocol: "udp"}
		return &clientLinkLease{taskID: id, route: makeClientLinkRoute(rule, from, to), listener: conn.ClientLinkListener{Token: token}}
	}
	leases := []*clientLinkLease{
		newLease(1, 1, 2, "A to B", networkA, networkB),
		newLease(2, 3, 4, "B to A", networkB, networkA),
	}
	type result struct {
		lease *clientLinkLease
		err   error
	}
	start := make(chan struct{})
	results := make(chan result, len(leases))
	for _, lease := range leases {
		go func() {
			<-start
			results <- result{lease, b.reserveClientLinkRoute(lease)}
		}()
	}
	close(start)
	var accepted, rejected *clientLinkLease
	for range leases {
		r := <-results
		switch {
		case r.err == nil:
			accepted = r.lease
		case errors.Is(r.err, file.ErrClientLinkRouteCycle):
			rejected = r.lease
		default:
			t.Fatalf("unexpected error: %v", r.err)
		}
	}
	if accepted == nil || rejected == nil {
		t.Fatal("expected exactly one route to be accepted")
	}
	b.releaseClientLinkRoute(accepted)
	if err := b.reserveClientLinkRoute(rejected); err != nil {
		t.Fatalf("reserve after route release: %v", err)
	}
}

func TestClientLinkRouteUnknownNetworkFallsBackToClientID(t *testing.T) {
	session := new(clientLinkSession)
	known := &clientLinkSession{network: conn.ClientLinkNetworkID{1}}
	rule := func(source, target int) *file.Tunnel {
		return &file.Tunnel{Client: &file.Client{Id: source}, TargetClientId: target,
			Mode: file.ModeClientLink, ServerIp: "127.0.0.1", Port: 8000, LinkProtocol: "all"}
	}
	a := makeClientLinkRoute(rule(1, 2), session, session)
	if err := file.CheckClientLinkRoute(a, nil); err != nil {
		t.Fatalf("two different clients with unknown networks: %v", err)
	}
	if err := file.CheckClientLinkRoute(makeClientLinkRoute(rule(2, 1), session, session), []file.ClientLinkRoute{a}); !errors.Is(err, file.ErrClientLinkRouteCycle) {
		t.Fatalf("cycle through matching client IDs: %v", err)
	}
	b := makeClientLinkRoute(rule(1, 2), known, session)
	if err := file.CheckClientLinkRoute(b, nil); err != nil {
		t.Fatalf("known to unknown network: %v", err)
	}
}
