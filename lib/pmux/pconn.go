package pmux

import (
	"net"
	"sync"
)

type PortConn struct {
	net.Conn
	mu     sync.Mutex
	prefix []byte
}

func newPortConn(conn net.Conn, prefix []byte) *PortConn {
	return &PortConn{Conn: conn, prefix: prefix}
}

func (c *PortConn) Read(b []byte) (int, error) {
	c.mu.Lock()
	if len(c.prefix) != 0 {
		n := copy(b, c.prefix)
		c.prefix = c.prefix[n:]
		c.mu.Unlock()
		return n, nil
	}
	c.prefix = nil
	c.mu.Unlock()
	return c.Conn.Read(b)
}
