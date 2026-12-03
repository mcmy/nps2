package rate

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// Policy describes one shared budget on the authenticated endpoint.
type Budget struct {
	Key            string
	BytesPerSecond int64
	live           *LiveBudget
}

// LiveBudget belongs to a local client. Reservations retain their generation
// so a refund for an old limit can never credit the replacement bucket.
type LiveBudget struct {
	current atomic.Pointer[Rate]
}

func newIngressRate(bps int64) *Rate {
	r := NewRate(bps)
	r.burstNs = int64(20 * time.Millisecond)
	atomic.StoreInt64(&r.tat, -r.burstNs)
	return r
}

// SetLimit is serialized by the client configuration lock.
func (l *LiveBudget) SetLimit(bps int64) {
	old := l.current.Load()
	if old.Limit() == bps {
		return
	}
	var next *Rate
	if bps > 0 {
		next = newIngressRate(bps)
	}
	l.current.Store(next)
	if old != nil {
		old.Stop()
	}
}

func (l *LiveBudget) Budget() Budget { return Budget{live: l} }

var ServerIngress IngressRegistry

type IngressRegistry struct {
	mu      sync.Mutex
	buckets map[string]*ingressBucket
}

type ingressBucket struct {
	*Rate
	live *LiveBudget
	refs int
}

type Ingress struct {
	buckets []*ingressBucket
	readCap int // Optional maximum requested by WrapStreamReader.
}

// Return the currently effective limit, including live configuration changes.
func (i *Ingress) limit() int64 {
	var limit int64
	for _, slot := range i.buckets {
		if n := slot.current().Limit(); n > 0 && (limit == 0 || n < limit) {
			limit = n
		}
	}
	return limit
}

const (
	maxStreamChunk         = 32 << 10
	streamWindowsPerSecond = 125 // 8 ms per window
)

// StreamChunk shares a scheduling window among this stream and reservations
// already waiting on the bucket. Idle connections do not consume a share.
func (r *Rate) StreamChunk() int {
	limit := r.Limit()
	if limit <= 0 {
		return maxStreamChunk
	}
	shares := 1 + int64(r.waiters.Load())
	return streamChunk(limit, shares)
}

func streamChunk(limit, shares int64) int {
	return int(max(int64(1), min(int64(maxStreamChunk), limit/streamWindowsPerSecond/shares)))
}

func (i *Ingress) chunk() int {
	size := maxStreamChunk
	if i.readCap > 0 {
		size = min(size, i.readCap)
	}
	for _, b := range i.buckets {
		size = min(size, b.current().StreamChunk())
	}
	return size
}

func (b *ingressBucket) current() *Rate {
	if b.live != nil {
		return b.live.current.Load()
	}
	return b.Rate
}

func (i *Ingress) Limited() bool {
	if i == nil {
		return false
	}
	for _, b := range i.buckets {
		if b.current().Limit() > 0 {
			return true
		}
	}
	return false
}

func (r *IngressRegistry) Acquire(policy []Budget) (*Ingress, func()) {
	if len(policy) == 0 {
		return nil, func() {}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.buckets == nil {
		r.buckets = make(map[string]*ingressBucket)
	}
	i := &Ingress{}
	var keys []string
	for _, b := range policy {
		if b.live != nil {
			i.buckets = append(i.buckets, &ingressBucket{live: b.live})
			continue
		}
		if b.BytesPerSecond <= 0 || b.Key == "" {
			continue
		}
		slot := r.buckets[b.Key]
		if slot == nil {
			slot = &ingressBucket{Rate: newIngressRate(b.BytesPerSecond)}
			r.buckets[b.Key] = slot
		} else {
			slot.SetLimit(b.BytesPerSecond)
		}
		slot.refs++
		i.buckets = append(i.buckets, slot)
		keys = append(keys, b.Key)
	}
	if len(i.buckets) == 0 {
		return nil, func() {}
	}
	return i, sync.OnceFunc(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, key := range keys {
			slot := r.buckets[key]
			slot.refs--
			if slot.refs == 0 {
				delete(r.buckets, key)
			}
		}
	})
}

// AllowPacket admits an entire datagram. An oversized packet may use the
// next interval's tokens, but a second packet cannot deepen that debt.
func (i *Ingress) AllowPacket(n int) bool {
	if i == nil || n <= 0 {
		return true
	}
	var charged [2]*Rate
	paid := charged[:0]
	for _, slot := range i.buckets {
		b := slot.current()
		if b == nil {
			continue
		}
		now := b.nowNs()
		for {
			prev := atomic.LoadInt64(&b.tat)
			if prev > now {
				for _, r := range paid {
					r.ReturnBucket(int64(n))
				}
				return false
			}
			next := clampAdd(max(prev, now-b.burstNs), bytesToNsCeil(int64(n), b.Limit()))
			if atomic.CompareAndSwapInt64(&b.tat, prev, next) {
				atomic.AddInt64(&b.bytesAcc, int64(n))
				paid = append(paid, b)
				break
			}
		}
	}
	return true
}

type pacedConn struct {
	net.Conn
	ingress         *Ingress
	ctx             context.Context
	cancel          func()
	release         func()
	writes, packets bool
	deadlineMu      sync.Mutex
	deadline        time.Time // deadline of the paced direction
	changed         chan struct{}
	readMu          sync.Mutex
	pending         []byte
	pendingErr      error
	socket          *receiveWindow
}

func (r *IngressRegistry) Wrap(c net.Conn, policy []Budget, writes, packets bool) net.Conn {
	return r.wrap(c, policy, writes, packets, 0)
}

func (r *IngressRegistry) wrap(c net.Conn, policy []Budget, writes, packets bool, readCap int) net.Conn {
	i, release := r.Acquire(policy)
	if i == nil {
		return c
	}

	i.readCap = readCap
	ctx, cancel := context.WithCancel(context.Background())
	pc := &pacedConn{Conn: c, ingress: i, ctx: ctx, cancel: cancel, release: release, writes: writes, packets: packets}
	if !writes && !packets {
		var tcp *net.TCPConn
		switch c := c.(type) {
		case *net.TCPConn:
			tcp = c
		case interface{ TCPReceiveConn() *net.TCPConn }:
			tcp = c.TCPReceiveConn()
		}
		if tcp != nil {
			pc.socket = newReceiveWindow(tcp)
			if pc.socket != nil {
				pc.socket.update(i.limit())
			}
		}
	}
	return pc
}

// WrapStreamReader also accepts an explicit upper bound for stream reads.
// Use Wrap to derive the reservation size entirely from the active budgets.
func (r *IngressRegistry) WrapStreamReader(c net.Conn, policy []Budget, maxRead int) net.Conn {
	return r.wrap(c, policy, false, false, maxRead)
}

func (c *pacedConn) wait(n int, paid []*Rate) ([]*Rate, error) {
	for _, slot := range c.ingress.buckets {
		for {
			b := slot.current()
			delay, stop := b.reserve(int64(n))
			err := c.waitReservation(b, time.Duration(delay), stop)
			if err != nil {
				b.ReturnBucket(int64(n))
				for _, r := range paid {
					r.ReturnBucket(int64(n))
				}
				return nil, err
			}
			if slot.live != nil && b != slot.current() {
				continue
			}
			paid = append(paid, b)
			break
		}
	}
	return paid, nil
}

func (c *pacedConn) waitReservation(bucket *Rate, delay time.Duration, stop <-chan struct{}) error {
	if delay > 0 {
		bucket.waiters.Add(1)
		defer bucket.waiters.Add(-1)
	}
	now := time.Now()
	ready := now.Add(delay)
	var timer *time.Timer
	for {
		c.deadlineMu.Lock()
		deadline := c.deadline
		if c.ctx.Err() != nil {
			c.deadlineMu.Unlock()
			return net.ErrClosed
		}
		if !deadline.IsZero() && !now.Before(deadline) {
			c.deadlineMu.Unlock()
			return os.ErrDeadlineExceeded
		}
		if !now.Before(ready) {
			c.deadlineMu.Unlock()
			return nil
		}
		if c.changed == nil {
			c.changed = make(chan struct{})
		}
		changed := c.changed
		c.deadlineMu.Unlock()

		wake := ready
		if !deadline.IsZero() && deadline.Before(wake) {
			wake = deadline
		}
		if timer == nil {
			timer = time.NewTimer(time.Until(wake))
			defer timer.Stop()
		} else {
			timer.Reset(time.Until(wake))
		}
		select {
		case <-timer.C:
		case <-changed:
		case <-c.ctx.Done():
		case <-stop:
			ready = time.Time{}
		}
		now = time.Now()
	}
}

func (c *pacedConn) setDeadline(t time.Time, set func(time.Time) error) error {
	c.deadlineMu.Lock()
	defer c.deadlineMu.Unlock()
	if err := set(t); err != nil {
		return err
	}
	c.deadline = t
	if c.changed != nil {
		close(c.changed)
		c.changed = nil
	}
	return nil
}

func (c *pacedConn) SetDeadline(t time.Time) error {
	return c.setDeadline(t, c.Conn.SetDeadline)
}

func (c *pacedConn) SetReadDeadline(t time.Time) error {
	if c.writes {
		return c.Conn.SetReadDeadline(t)
	}
	return c.setDeadline(t, c.Conn.SetReadDeadline)
}

func (c *pacedConn) SetWriteDeadline(t time.Time) error {
	if !c.writes {
		return c.Conn.SetWriteDeadline(t)
	}
	return c.setDeadline(t, c.Conn.SetWriteDeadline)
}

func (c *pacedConn) Read(p []byte) (int, error) {
	if c.writes {
		return c.Conn.Read(p)
	}
	if c.packets {
		for {
			n, err := c.Conn.Read(p)
			if err != nil || c.ingress.AllowPacket(n) {
				return n, err
			}
		}
	}
	c.readMu.Lock()
	defer c.readMu.Unlock()
	var charged [2]*Rate
	if len(c.pending) > 0 {
		n := min(len(p), len(c.pending), c.ingress.chunk())
		if _, err := c.wait(n, charged[:0]); err != nil {
			return 0, err
		}
		copy(p, c.pending[:n])
		c.pending = c.pending[n:]
		if len(c.pending) > 0 {
			return n, nil
		}
		err := c.pendingErr
		c.pending, c.pendingErr = nil, nil
		return n, err
	}
	if c.socket != nil {
		c.socket.update(c.ingress.limit())
	}
	n, err := c.Conn.Read(p[:min(len(p), c.ingress.chunk())])
	if n > 0 {
		// A live limit can drop while the underlying Read is blocked.
		// Only a lower configured limit requires buffering bytes already read.
		// Changes in contention guide the next read without copying this one.
		limit := c.ingress.limit()
		if cap := streamChunk(limit, 1); limit > 0 && n > cap {
			c.pending = append([]byte(nil), p[cap:n]...)
			c.pendingErr, err = err, nil
			n = cap
		}
		if _, waitErr := c.wait(n, charged[:0]); waitErr != nil {
			if errors.Is(waitErr, os.ErrDeadlineExceeded) {
				c.pending = append(append([]byte(nil), p[:n]...), c.pending...)
				if err != nil {
					c.pendingErr = err
				}
			}
			return 0, waitErr
		}
	}
	return n, err
}
func (c *pacedConn) Write(p []byte) (int, error) {
	if !c.writes {
		return c.Conn.Write(p)
	}
	total := 0
	for len(p) > 0 {
		chunk := p[:min(len(p), c.ingress.chunk())]
		var charged [2]*Rate
		paid, err := c.wait(len(chunk), charged[:0])
		if err != nil {
			return total, err
		}
		n, err := c.Conn.Write(chunk)
		if unused := len(chunk) - n; unused > 0 {
			for _, b := range paid {
				b.ReturnBucket(int64(unused))
			}
		}
		total += n
		if err != nil {
			return total, err
		}
		if n != len(chunk) {
			return total, io.ErrShortWrite
		}
		p = p[n:]
	}
	return total, nil
}
func (c *pacedConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return errors.ErrUnsupported
}
func (c *pacedConn) Close() error {
	c.cancel()
	err := c.Conn.Close()
	c.release()
	return err
}
