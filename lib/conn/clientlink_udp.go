package conn

import (
	"net"
	"sync"
	"time"
)

// clientLinkUDP counts completed datagrams in both directions as activity.
// Closing the stream on idle also wakes a mux read that was already blocked.
type clientLinkUDP struct {
	net.Conn
	idle time.Duration

	mu           sync.Mutex
	lastActivity time.Time
	timer        *time.Timer
	closed       bool
}

func newClientLinkUDP(stream net.Conn, idle time.Duration) *clientLinkUDP {
	c := &clientLinkUDP{Conn: WrapFramed(stream), idle: idle, lastActivity: time.Now()}
	c.mu.Lock()
	c.timer = time.AfterFunc(idle, c.expire)
	c.mu.Unlock()
	return c
}

func (c *clientLinkUDP) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err == nil {
		c.markActivity()
	}
	return n, err
}

func (c *clientLinkUDP) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err == nil {
		c.markActivity()
	}
	return n, err
}

func (c *clientLinkUDP) markActivity() {
	c.mu.Lock()
	c.lastActivity = time.Now()
	c.mu.Unlock()
}

func (c *clientLinkUDP) expire() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if remaining := c.idle - time.Since(c.lastActivity); remaining > 0 {
		c.timer.Reset(remaining)
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()
	_ = c.Conn.Close()
}

func (c *clientLinkUDP) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.timer.Stop()
	c.mu.Unlock()
	return c.Conn.Close()
}
