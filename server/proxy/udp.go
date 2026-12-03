package proxy

import (
	"context"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/lib/logs"
	"github.com/mcmy/nps2/lib/rate"
)

type packet struct {
	expires time.Time
	buf     []byte
}

type entry struct {
	queueMu     sync.Mutex // synchronize enqueue with cancellation and drain
	ch          chan packet
	conn        net.Conn
	ctx         context.Context
	cancel      context.CancelFunc
	queuedBytes atomic.Int64
}

type UdpModeServer struct {
	*BaseServer
	listener    *net.UDPConn
	entries     sync.Map      // key: clientAddr.String(), value: *entry
	readTimeout time.Duration // idle timeout for back-channel reads
	lifecycleMu sync.Mutex
	closed      bool
}

func NewUdpModeServer(bridge NetBridge, task *file.Tunnel, allowLocalProxy bool) *UdpModeServer {
	return &UdpModeServer{
		BaseServer:  NewBaseServer(bridge, task, allowLocalProxy),
		readTimeout: 60 * time.Second,
	}
}

func (s *UdpModeServer) Start() error {
	if err := s.Prepare(); err != nil {
		return err
	}
	return s.Serve()
}

func (s *UdpModeServer) Prepare() error {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if s.closed {
		return net.ErrClosed
	}
	if s.listener != nil {
		return nil
	}
	if s.Task.ServerIp == "" {
		s.Task.ServerIp = "0.0.0.0"
	}

	var err error
	s.listener, err = net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP(s.Task.ServerIp), Port: s.Task.Port})
	return err
}

func (s *UdpModeServer) Serve() error {
	s.lifecycleMu.Lock()
	listener := s.listener
	closed := s.closed
	s.lifecycleMu.Unlock()
	if closed || listener == nil {
		return net.ErrClosed
	}
	policy := s.Task.LocalIngressPolicy("upload")
	ingress, release := rate.ServerIngress.Acquire(policy)
	defer release()
	buf := common.BufPool.Get()
	defer common.BufPool.Put(buf)
	for {
		n, addr, err := listener.ReadFromUDP(buf)
		if err != nil {
			if strings.Contains(err.Error(), "use of closed network connection") {
				break
			}
			continue
		}

		// IP blacklist check
		if s.Bridge.IsServer() && IsIPBlacklisted(addr.String(), s.Task.Client) {
			continue
		}

		//logs.Trace("New udp packet from client %d: %v", s.Task.Client.Id, addr)
		if !ingress.AllowPacket(n) {
			continue
		}
		limited := ingress.Limited()
		queueCapacity := 1024
		if limited {
			queueCapacity = 16
		}
		queueBytes := int64(max(queueCapacity*common.PoolSizeUdp, conn.MaxFramePayload))
		key := addr.String()
		v, loaded := s.entries.Load(key)
		if !loaded {
			logs.Trace("New udp packet from client %d: %v", s.Task.Client.Id, addr)
			ctx, cancel := context.WithCancel(context.Background())
			ent := &entry{
				ch:     make(chan packet, queueCapacity),
				ctx:    ctx,
				cancel: cancel,
			}
			// The first admitted packet waits for link setup in the same FIFO.
			ent.enqueue(buf[:n], time.Time{}, queueBytes)
			s.lifecycleMu.Lock()
			if s.closed {
				s.lifecycleMu.Unlock()
				ent.cancel()
				ent.drain()
				return nil
			}
			s.entries.Store(key, ent)
			s.lifecycleMu.Unlock()
			go s.clientWorker(addr, ent)
			continue
		}
		ent := v.(*entry)
		var expires time.Time
		if limited {
			expires = time.Now().Add(200 * time.Millisecond)
		}
		ent.enqueue(buf[:n], expires, queueBytes)
	}

	return nil
}

// Serve is the sole producer. Charge the retained buffer capacity until dequeue.
func (ent *entry) enqueue(data []byte, expires time.Time, budget int64) {
	ent.queueMu.Lock()
	defer ent.queueMu.Unlock()
	size := max(len(data), common.PoolSizeUdp)
	if ent.ctx.Err() != nil || len(ent.ch) == cap(ent.ch) || ent.queuedBytes.Load()+int64(size) > budget {
		return
	}
	var buf []byte
	if size == common.PoolSizeUdp {
		buf = common.BufPoolUdp.Get()[:len(data)]
	} else {
		buf = make([]byte, len(data))
	}
	copy(buf, data)
	ent.queuedBytes.Add(int64(cap(buf)))
	ent.ch <- packet{buf: buf, expires: expires}
}

func (ent *entry) drain() {
	ent.queueMu.Lock()
	defer ent.queueMu.Unlock()
	for {
		select {
		case pkt := <-ent.ch:
			ent.queuedBytes.Add(-int64(cap(pkt.buf)))
			common.BufPoolUdp.Put(pkt.buf)
		default:
			return
		}
	}
}

func (s *UdpModeServer) clientWorker(addr *net.UDPAddr, ent *entry) {
	key := addr.String()
	defer func() {
		ent.cancel()
		s.entries.Delete(key)
		if ent.conn != nil {
			_ = ent.conn.Close()
		}
		ent.drain()
	}()

	if s.Bridge.IsServer() {
		if err := s.CheckFlowAndConnNum(s.Task.Client); err != nil {
			logs.Warn("client Id %d, task Id %d flow/conn limit: %v", s.Task.Client.Id, s.Task.Id, err)
			return
		}
		if err := conn.CheckFlowLimits(s.Task.Flow, "Task", time.Now()); err != nil {
			logs.Warn("client Id %d, task Id %d flow/conn limit: %v", s.Task.Client.Id, s.Task.Id, err)
			return
		}
		defer s.Task.Client.CutConn()
		s.Task.AddConn()
		defer s.Task.CutConn()
	}
	isLocal := s.AllowLocalProxy && s.Task.Target.LocalProxy || s.Task.Client.Id < 0
	link := conn.NewLink(common.CONN_UDP, s.Task.Target.TargetStr, s.Task.Client.Cnf.Crypt, s.Task.Client.Cnf.Compress, key, isLocal)
	link.Ingress = s.DownloadIngress(s.Task, link.LocalProxy || s.Task.Client.Id < 0)
	clientConn, err := s.Bridge.SendLinkInfo(s.Task.Client.Id, link, s.Task)
	if err != nil {
		logs.Trace("SendLinkInfo error: %v", err)
		return
	}
	target := conn.GetConn(clientConn, s.Task.Client.Cnf.Crypt, s.Task.Client.Cnf.Compress, s.Task.Client.Rate, true, isLocal)
	target = rate.NewDirectionalRateConn(target, s.Task.RateIn, s.Task.RateOut)
	flowConn := conn.NewFlowConn(target, s.Task.Flow, s.Task.Client.Flow)
	if isLocal && s.Bridge.IsServer() {
		ent.conn = flowConn
	} else {
		ent.conn = conn.WrapFramed(flowConn)
	}

	go func() {
		buf := common.BufPool.Get()
		defer common.BufPool.Put(buf)

		for {
			select {
			case <-ent.ctx.Done():
				return
			default:
			}

			_ = clientConn.SetReadDeadline(time.Now().Add(s.readTimeout))
			nr, err := ent.conn.Read(buf)
			if err != nil {
				logs.Trace("back-channel read error or idle: %v", err)
				ent.cancel()
				return
			}
			if _, err := s.listener.WriteTo(buf[:nr], addr); err != nil {
				if common.IsMessageTooLong(err) {
					continue
				}
				logs.Warn("error writing back to client: %v", err)
				ent.cancel()
				return
			}
		}
	}()

	var header []byte
	if s.Task.Target.ProxyProtocol != 0 {
		header = conn.BuildProxyProtocolHeaderByAddr(addr, &net.UDPAddr{Port: s.Task.Port}, s.Task.Target.ProxyProtocol)
	}
	for {
		select {
		case <-ent.ctx.Done():
			return
		case pkt, ok := <-ent.ch:
			if !ok {
				return
			}
			ent.queuedBytes.Add(-int64(cap(pkt.buf)))
			if ent.ctx.Err() != nil {
				common.BufPoolUdp.Put(pkt.buf)
				return
			}
			if !pkt.expires.IsZero() && time.Now().After(pkt.expires) {
				common.BufPoolUdp.Put(pkt.buf)
				continue
			}
			data := pkt.buf
			if len(header) != 0 {
				if len(header)+len(data) > conn.MaxFramePayload {
					common.BufPoolUdp.Put(pkt.buf)
					continue
				}
				data = append(header, data...)
			}
			_, err := ent.conn.Write(data)
			common.BufPoolUdp.Put(pkt.buf)
			if common.IsMessageTooLong(err) {
				continue
			}
			if err != nil {
				ent.cancel()
				return
			}
			header = nil
		}
	}
}

func (s *UdpModeServer) Close() error {
	s.lifecycleMu.Lock()
	s.closed = true
	listener := s.listener
	s.lifecycleMu.Unlock()
	if listener != nil {
		_ = listener.Close()
	}
	s.entries.Range(func(key, value interface{}) bool {
		ent := value.(*entry)
		ent.cancel()
		ent.drain()
		return true
	})
	return nil
}
