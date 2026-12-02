package client

import (
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func localClientLinkNetwork() string {
	value, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return ""
	}
	boot, err := uuid.Parse(value)
	if err != nil || boot == uuid.Nil {
		return ""
	}
	return "darwin:" + boot.String()
}
