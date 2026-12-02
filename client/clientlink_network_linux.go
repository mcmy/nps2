package client

import (
	"fmt"
	"os"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func localClientLinkNetwork() string {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	boot, err := uuid.Parse(strings.TrimSpace(string(raw)))
	if err != nil || boot == uuid.Nil {
		return ""
	}
	var namespace unix.Stat_t
	if unix.Stat("/proc/thread-self/ns/net", &namespace) != nil &&
		unix.Stat("/proc/self/ns/net", &namespace) != nil {
		return ""
	}
	return fmt.Sprintf("linux:%s:%d:%d", boot, namespace.Dev, namespace.Ino)
}
