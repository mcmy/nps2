package pmux

import (
	"net"
	"sync"
)

type PortListener struct {
	connCh chan *PortConn
	addr   net.Addr
	mux    *PortMux
	done   chan struct{}
	once   sync.Once
}

func NewPortListener(connCh chan *PortConn, addr net.Addr) *PortListener {
	return &PortListener{connCh: connCh, addr: addr, done: make(chan struct{})}
}

func (l *PortListener) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	case c := <-l.connCh:
		if c == nil {
			return nil, net.ErrClosed
		}
		if l.isClosed() {
			if l.mux != nil {
				l.mux.discard(c.Conn)
			} else {
				_ = c.Close()
			}
			return nil, net.ErrClosed
		}
		if l.mux != nil && !l.mux.claim(c.Conn) {
			return nil, net.ErrClosed
		}
		return c, nil
	}
}

func (l *PortListener) isClosed() bool {
	select {
	case <-l.done:
		return true
	default:
		return false
	}
}

func (l *PortListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *PortListener) Addr() net.Addr {
	if l.mux != nil {
		return l.mux.Addr()
	}
	return l.addr
}
