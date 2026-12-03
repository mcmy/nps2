//go:build !windows
// +build !windows

package daemon

import (
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/mcmy/nps2/lib/npsconfig"
)

func init() {
	s := make(chan os.Signal, 1)
	signal.Notify(s, syscall.SIGUSR1)
	go func() {
		for {
			<-s
			if err := npsconfig.Reload(); err != nil {
				log.Printf("reload NPS configuration: %v", err)
			}
		}
	}()
}
