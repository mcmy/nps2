package client

import (
	"crypto/sha256"
	"os"
	"strings"

	"github.com/mcmy/nps2/lib/conn"
)

func clientLinkNetworkID() conn.ClientLinkNetworkID {
	return resolveClientLinkNetworkID(localClientLinkNetwork(), os.Getenv("NPC_CLIENTLINK_NETWORK_ID"))
}

// Prefer the detected network so different manual group values cannot split
// an automatically detected loopback network.
func resolveClientLinkNetworkID(network, group string) conn.ClientLinkNetworkID {
	if network != "" {
		return sha256.Sum256([]byte("clientlink-network:local:" + network))
	}
	if group = strings.TrimSpace(group); group != "" {
		return sha256.Sum256([]byte("clientlink-network:group:" + group))
	}
	return conn.ClientLinkNetworkID{}
}
