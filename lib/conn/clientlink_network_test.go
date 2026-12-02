package conn

import "testing"

func TestClientLinkCapabilityNetworkIdentity(t *testing.T) {
	identity := ClientLinkNetworkID{1, 2, 3}
	for _, tt := range []struct {
		name    string
		wire    []byte
		want    ClientLinkNetworkID
		capable bool
	}{
		{name: "current", wire: AppendClientLinkCapability(nil, identity), want: identity, capable: true},
		{name: "original", wire: []byte(ClientLinkCapability), capable: true},
		{name: "older NPC"},
		{name: "truncated identity", wire: append([]byte(ClientLinkCapability), 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, capable := ParseClientLinkCapability(tt.wire)
			if got != tt.want || capable != tt.capable {
				t.Fatalf("parsed (%x, %t), want (%x, %t)", got, capable, tt.want, tt.capable)
			}
		})
	}
}
