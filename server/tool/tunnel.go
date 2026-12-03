package tool

import (
	"errors"
	"net"
	"sync"
	"sync/atomic"

	"github.com/mcmy/nps2/lib/conn"
)

type Dialer interface {
	DialVirtual(remote string) (net.Conn, error)
	ServeVirtual(c net.Conn)
}

var lookup atomic.Value // holds: func(int) (Dialer, bool)

func SetLookup(fn func(int) (Dialer, bool)) {
	lookup.Store(fn)
}

func GetTunnelConn(id int, remote string) (net.Conn, error) {
	v := lookup.Load()
	if v == nil {
		return nil, errors.New("tunnel lookup not set")
	}
	fn := v.(func(int) (Dialer, bool))
	d, ok := fn(id)
	if !ok || d == nil {
		return nil, errors.New("tunnel not found")
	}
	return d.DialVirtual(remote)
}

var webServerListener struct {
	sync.RWMutex
	listener *conn.VirtualListener
}

func RegisterWebServerListener(listener *conn.VirtualListener) bool {
	webServerListener.Lock()
	defer webServerListener.Unlock()
	if webServerListener.listener != nil {
		return false
	}
	webServerListener.listener = listener
	return true
}

func UnregisterWebServerListener(listener *conn.VirtualListener) {
	webServerListener.Lock()
	defer webServerListener.Unlock()
	if webServerListener.listener == listener {
		webServerListener.listener = nil
	}
}

func GetWebServerConn(remote string) (net.Conn, error) {
	// Do not let a virtual dial enqueue a connection after the listener is
	// unregistered and its queue is drained during shutdown.
	webServerListener.RLock()
	defer webServerListener.RUnlock()
	listener := webServerListener.listener
	if listener == nil {
		return nil, errors.New("web server not set")
	}
	return listener.DialVirtual(remote)
}
