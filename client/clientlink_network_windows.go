package client

import (
	"fmt"
	"net"
	"strings"
	"unsafe"

	"github.com/google/uuid"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func localClientLinkNetwork() string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return ""
	}
	defer key.Close()

	value, _, err := key.GetStringValue("MachineGuid")
	if err != nil {
		return ""
	}
	machine, err := uuid.Parse(strings.TrimSpace(value))
	if err != nil || machine == uuid.Nil {
		return ""
	}

	luid := windowsClientLinkLoopbackLUID()
	if luid == 0 {
		return ""
	}
	return fmt.Sprintf("windows:%s:%d", machine, luid)
}

func windowsClientLinkLoopbackLUID() uint64 {
	// Enumerate the visible IPv4 adapters in the current routing compartment.
	// The loopback interface's LUID identifies it within the machine.
	const flags = windows.GAA_FLAG_SKIP_ANYCAST | windows.GAA_FLAG_SKIP_MULTICAST |
		windows.GAA_FLAG_SKIP_DNS_SERVER | windows.GAA_FLAG_SKIP_FRIENDLY_NAME
	size := uint32(15000)
	for {
		buf := make([]byte, size)
		adapters := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_INET, flags, 0, adapters, &size)
		if err == nil && size > 0 {
			return windowsLoopbackAdapterLUID(adapters)
		}
		if err != windows.ERROR_BUFFER_OVERFLOW || size <= uint32(len(buf)) {
			return 0
		}
	}
}

func windowsLoopbackAdapterLUID(adapters *windows.IpAdapterAddresses) uint64 {
	loopback := net.IPv4(127, 0, 0, 1)
	var luid uint64
	for adapter := adapters; adapter != nil; adapter = adapter.Next {
		if adapter.IfType != windows.IF_TYPE_SOFTWARE_LOOPBACK {
			continue
		}
		for addr := adapter.FirstUnicastAddress; addr != nil; addr = addr.Next {
			if addr.Address.Sockaddr == nil || !addr.Address.IP().Equal(loopback) {
				continue
			}
			if adapter.Luid == 0 || (luid != 0 && luid != adapter.Luid) {
				return 0
			}
			luid = adapter.Luid
			break
		}
	}
	return luid
}
