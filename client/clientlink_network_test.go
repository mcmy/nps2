package client

import (
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/mcmy/nps2/lib/conn"
)

func TestClientLinkNetworkIdentity(t *testing.T) {
	const subprocess = "NPC_TEST_CLIENTLINK_NETWORK_SUBPROCESS"
	t.Setenv("NPC_CLIENTLINK_NETWORK_ID", "")
	if os.Getenv(subprocess) == "1" {
		t.Setenv("NPC_CLIENTLINK_NETWORK_ID", "different-manual-group")
	}
	local := clientLinkNetworkID()
	if os.Getenv(subprocess) == "1" {
		fmt.Printf("%x", local)
		os.Exit(0)
	}
	if local == (conn.ClientLinkNetworkID{}) {
		t.Skip("loopback network identity unavailable on this system")
	}
	t.Setenv(subprocess, "1")
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestClientLinkNetworkIdentity$")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("identity from separate NPC process: %v: %s", err, output)
	}
	if string(output) != hex.EncodeToString(local[:]) {
		t.Fatalf("separate processes on the same system disagree: %s vs %x", output, local)
	}
}

func TestClientLinkNetworkGroup(t *testing.T) {
	groupA := resolveClientLinkNetworkID("", "clientlink-network-a")
	if got := resolveClientLinkNetworkID("", " clientlink-network-a "); got != groupA || got == (conn.ClientLinkNetworkID{}) {
		t.Fatalf("same configured group produced %x, want %x", got, groupA)
	}
	if got := resolveClientLinkNetworkID("", "clientlink-network-b"); got == groupA || got == (conn.ClientLinkNetworkID{}) {
		t.Fatalf("different configured group produced %x", got)
	}
	if got := resolveClientLinkNetworkID("", " "); got != (conn.ClientLinkNetworkID{}) {
		t.Fatalf("unavailable detection and empty group produced %x", got)
	}
	detected := resolveClientLinkNetworkID("detected-network", "")
	if got := resolveClientLinkNetworkID("detected-network", "clientlink-network-a"); got != detected || got == groupA {
		t.Fatalf("manual group overrode detected identity: %x, want %x", got, detected)
	}
}
