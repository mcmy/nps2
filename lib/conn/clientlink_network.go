package conn

import "crypto/sha256"

type ClientLinkNetworkID [sha256.Size]byte

// AppendClientLinkCapability adds the loopback network identity after the
// original capability marker. The hello encrypts and authenticates this field.
func AppendClientLinkCapability(buf []byte, network ClientLinkNetworkID) []byte {
	buf = append(buf, ClientLinkCapability...)
	if network != (ClientLinkNetworkID{}) {
		buf = append(buf, network[:]...)
	}
	return buf
}

func ParseClientLinkCapability(buf []byte) (ClientLinkNetworkID, bool) {
	var network ClientLinkNetworkID
	if len(buf) == len(ClientLinkCapability) && string(buf) == ClientLinkCapability {
		return network, true
	}
	if len(buf) != len(ClientLinkCapability)+len(network) || string(buf[:len(ClientLinkCapability)]) != ClientLinkCapability {
		return network, false
	}
	copy(network[:], buf[len(ClientLinkCapability):])
	return network, true
}
