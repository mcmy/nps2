package client

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/logs"
	"github.com/mcmy/nps2/lib/mux"
	"github.com/mcmy/nps2/lib/rate"
	"github.com/quic-go/quic-go"
)

func (s *TRPClient) handleClientLinkCommand(raw net.Conn, kind string) {
	_ = raw.SetDeadline(time.Now().Add(conn.ClientLinkTimeout))
	auth, err := conn.ChallengeClientLink(raw, s.clientLinkKey)
	if err != nil {
		return
	}
	switch kind {
	case conn.ClientLinkListen:
		var request conn.ClientLinkListener
		if err := auth.Receive(raw, kind, &request); err == nil {
			s.serveClientLink(raw, auth, request)
		}
	case conn.ClientLinkDial:
		var request conn.ClientLinkTarget
		if err := auth.Receive(raw, kind, &request); err == nil {
			s.dialClientLink(raw, auth, request)
		}
	}
}

func (s *TRPClient) dialClientLink(raw net.Conn, auth *conn.ClientLinkAuth, request conn.ClientLinkTarget) {
	setup, finish := context.WithTimeout(s.ctx, conn.ClientLinkTimeout)
	defer finish()
	if !conn.ClientLinkNetworkAllowed(common.CONN_ALL, request.Network) {
		_ = auth.SendStatus(raw, conn.ClientLinkDial, errors.New("invalid clientlink network"))
		return
	}
	address, err := conn.ClientLinkAddress("127.0.0.1", request.Port)
	if err != nil {
		_ = auth.SendStatus(raw, conn.ClientLinkDial, err)
		return
	}
	dialer := net.Dialer{}
	target, err := dialer.DialContext(setup, request.Network, address)
	if err != nil {
		_ = auth.SendStatus(raw, conn.ClientLinkDial, err)
		return
	}
	defer target.Close()
	if err := auth.SendStatus(raw, conn.ClientLinkDial, nil); err != nil {
		return
	}
	data, err := auth.DataConn(setup, raw, request.Network, request.Crypt, false)
	if err != nil {
		return
	}
	finish()
	defer data.Close()
	target = s.ingress.Wrap(target, request.Ingress, false, request.Network == common.CONN_UDP)
	relayClientLink(s.ctx, data, target, request.Network)
}

func (s *TRPClient) serveClientLink(raw net.Conn, auth *conn.ClientLinkAuth, request conn.ClientLinkListener) {
	tcp, udp, err := listenClientLink(request)
	if err != nil {
		_ = auth.SendStatus(raw, conn.ClientLinkListen, err)
		logs.Debug("Clientlink listener failed: %v", err)
		return
	}

	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	stop := conn.CloseClientLinkOnDone(ctx, raw)
	defer stop()

	var listeners sync.WaitGroup
	defer func() {
		cancel()
		if tcp != nil {
			_ = tcp.Close()
		}
		if udp != nil {
			_ = udp.Close()
		}
		listeners.Wait()
	}()

	if err := auth.SendStatus(raw, conn.ClientLinkListen, nil); err != nil {
		return
	}
	_ = raw.SetDeadline(time.Time{})
	if tcp != nil {
		listeners.Go(func() {
			defer cancel()
			s.serveClientLinkTCP(ctx, tcp, request)
		})
	}
	if udp != nil {
		listeners.Go(func() {
			defer cancel()
			s.serveClientLinkUDP(ctx, udp, request)
		})
	}
	var closed [1]byte
	_, _ = raw.Read(closed[:])
}

func listenClientLink(request conn.ClientLinkListener) (net.Listener, *net.UDPConn, error) {
	if len(request.Token) != 64 {
		return nil, nil, errors.New("invalid clientlink lease token")
	}
	address, err := conn.ClientLinkAddress(request.IP, request.Port)
	if err != nil {
		return nil, nil, err
	}
	wantTCP := conn.ClientLinkNetworkAllowed(request.Protocol, common.CONN_TCP)
	wantUDP := conn.ClientLinkNetworkAllowed(request.Protocol, common.CONN_UDP)
	if !wantTCP && !wantUDP {
		return nil, nil, errors.New("invalid clientlink listener protocol")
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, nil, err
	}
	family := "6"
	ip := net.ParseIP(host)
	if ip.To4() != nil {
		family = "4"
	}

	var tcp net.Listener
	if wantTCP {
		var config net.ListenConfig
		if size, _ := clientLinkTCPBuffers(ip, request.Ingress); size > 0 {
			config.Control = func(_, _ string, raw syscall.RawConn) error {
				return raw.Control(func(fd uintptr) {
					if err := setReceiveBuffer(fd, size); err != nil {
						logs.Trace("clientlink TCP receive buffer: %v", err)
					}
				})
			}
		}
		tcp, err = config.Listen(context.Background(), common.CONN_TCP+family, address)
		if err != nil {
			return nil, nil, err
		}
	}
	var udp *net.UDPConn
	if wantUDP {
		network := common.CONN_UDP + family
		addr, resolveErr := net.ResolveUDPAddr(network, address)
		err = resolveErr
		if err == nil {
			udp, err = net.ListenUDP(network, addr)
		}
		if err != nil {
			if tcp != nil {
				_ = tcp.Close()
			}
			return nil, nil, err
		}
	}
	return tcp, udp, nil
}

// A local producer can queue seconds of data before a slow relay
// starts. Set the listener window before the handshake. Leave fast paths
// and non-loopback paths eligible for kernel receive-window autotuning.
func clientLinkTCPBuffers(ip net.IP, policy []rate.Budget) (receiveBuffer, maxRead int) {
	if !ip.IsLoopback() {
		return 0, 0
	}
	var limit int64
	for _, b := range policy {
		if b.Key != "" && b.BytesPerSecond > 0 && (limit == 0 || b.BytesPerSecond < limit) {
			limit = b.BytesPerSecond
		}
	}
	if limit == 0 || limit > 1<<20 {
		return 0, 0
	}
	// Allow roughly 80 ms of input, with a floor for small bursts.
	// Reserve up to 8 ms per read so a busy stream leaves room for small reads.
	return int(max(int64(16<<10), 4*(limit/50))), int(max(int64(1), limit/125))
}

func (s *TRPClient) serveClientLinkTCP(ctx context.Context, listener net.Listener, request conn.ClientLinkListener) {
	_, maxRead := clientLinkTCPBuffers(listener.Addr().(*net.TCPAddr).IP, request.Ingress)
	// Leave excess requests in the kernel backlog while bridge handshakes are pending.
	pending := make(chan struct{}, 64)
	for {
		select {
		case pending <- struct{}{}:
		case <-ctx.Done():
			return
		}
		source, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer source.Close()
			data, err := s.openClientLinkSource(ctx, request, common.CONN_TCP, source.RemoteAddr().String())
			<-pending
			if err != nil {
				return
			}
			defer data.Close()
			source = s.ingress.WrapStreamReader(source, request.Ingress, maxRead)
			relayClientLink(ctx, source, data, common.CONN_TCP)
		}()
	}
}

const (
	clientLinkUDPSessionLimit = 1024
	clientLinkUDPQueue        = 16
	clientLinkUDPQueuedBytes  = 4 << 20
)

type clientLinkPacket struct {
	data    []byte
	expires time.Time
}

type clientLinkUDPSession struct {
	source  netip.AddrPort
	packets chan clientLinkPacket
	mu      sync.Mutex
	closed  bool
}

func (s *clientLinkUDPSession) enqueue(packet []byte, queued *atomic.Int64, expires time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.packets) >= cap(s.packets) {
		return false
	}
	if queued.Add(int64(len(packet))) > clientLinkUDPQueuedBytes {
		queued.Add(-int64(len(packet)))
		return false
	}
	s.packets <- clientLinkPacket{data: append([]byte(nil), packet...), expires: expires}
	return true
}

func (s *clientLinkUDPSession) close(queued *atomic.Int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	close(s.packets)
	for packet := range s.packets {
		queued.Add(-int64(len(packet.data)))
	}
}

func (s *TRPClient) serveClientLinkUDP(ctx context.Context, socket *net.UDPConn, request conn.ClientLinkListener) {
	ingress, release := s.ingress.Acquire(request.Ingress)
	defer release()
	var sessions sync.Map
	var queued atomic.Int64
	active := make(chan struct{}, clientLinkUDPSessionLimit)
	buffer := common.BufPool.Get()
	defer common.BufPool.Put(buffer)

	for {
		n, source, err := socket.ReadFromUDPAddrPort(buffer)
		if err != nil {
			return
		}
		if !ingress.AllowPacket(n) {
			continue
		}
		source = netip.AddrPortFrom(source.Addr().Unmap(), source.Port())
		value, ok := sessions.Load(source)
		if !ok {
			select {
			case active <- struct{}{}:
			default:
				continue
			}
			session := &clientLinkUDPSession{source: source, packets: make(chan clientLinkPacket, clientLinkUDPQueue)}
			if !session.enqueue(buffer[:n], &queued, time.Time{}) {
				<-active
				continue
			}
			sessions.Store(source, session)
			go func() {
				defer func() {
					sessions.Delete(source)
					session.close(&queued)
					<-active
				}()
				s.forwardClientLinkUDP(ctx, socket, request, session, &queued)
			}()
			continue
		}
		var expires time.Time
		if ingress != nil {
			expires = time.Now().Add(200 * time.Millisecond)
		}
		value.(*clientLinkUDPSession).enqueue(buffer[:n], &queued, expires)
	}
}

func (s *TRPClient) forwardClientLinkUDP(ctx context.Context, socket *net.UDPConn, request conn.ClientLinkListener, session *clientLinkUDPSession, queued *atomic.Int64) {
	data, err := s.openClientLinkSource(ctx, request, common.CONN_UDP, session.source.String())
	if err != nil {
		return
	}
	defer data.Close()
	stop := conn.CloseClientLinkOnDone(ctx, data)
	defer stop()

	done := make(chan struct{})
	go func() {
		defer close(done)
		buffer := common.BufPool.Get()
		defer common.BufPool.Put(buffer)
		for {
			n, err := data.Read(buffer)
			if err != nil {
				return
			}
			if _, err := socket.WriteToUDPAddrPort(buffer[:n], session.source); err != nil {
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case packet := <-session.packets:
			queued.Add(-int64(len(packet.data)))
			if ctx.Err() != nil {
				return
			}
			if !packet.expires.IsZero() && time.Now().After(packet.expires) {
				continue
			}
			_, err := data.Write(packet.data)
			if err != nil {
				return
			}
		}
	}
}

func (s *TRPClient) openClientLinkSource(ctx context.Context, request conn.ClientLinkListener, network, remote string) (net.Conn, error) {
	setup, finish := context.WithTimeout(ctx, conn.ClientLinkTimeout)
	defer finish()
	var raw net.Conn
	switch t := s.clientLinkMux.(type) {
	case *mux.Mux:
		mc, err := t.NewConnContext(setup)
		if err != nil {
			return nil, err
		}
		raw = mc
	case *quic.Conn:
		stream, err := t.OpenStreamSync(setup)
		if err != nil {
			return nil, err
		}
		raw = conn.NewQuicStreamConn(stream, t)
	default:
		return nil, errors.New("clientlink tunnel is unavailable")
	}

	stop := conn.CloseClientLinkOnDone(ctx, raw)
	defer stop()
	data, err := s.requestClientLinkSource(setup, raw, request, network, remote)
	if err != nil {
		_ = raw.Close()
		return nil, err
	}
	return data, nil
}

func (s *TRPClient) requestClientLinkSource(ctx context.Context, raw net.Conn, listener conn.ClientLinkListener, network, remote string) (net.Conn, error) {
	c := conn.NewConn(raw)
	_ = raw.SetWriteDeadline(time.Now().Add(conn.ClientLinkTimeout))
	if err := SendType(c, common.WORK_CLIENT_LINK, s.uuid); err != nil {
		return nil, err
	}
	_ = raw.SetDeadline(time.Now().Add(conn.ClientLinkTimeout))
	auth, err := conn.ReadClientLinkChallenge(raw, s.clientLinkKey)
	if err != nil {
		return nil, err
	}
	request := conn.ClientLinkSource{Token: listener.Token, Network: network, Remote: remote}
	if err := auth.Send(raw, common.WORK_CLIENT_LINK, request); err != nil {
		return nil, err
	}
	if err := auth.ReceiveStatus(raw, common.WORK_CLIENT_LINK); err != nil {
		return nil, err
	}
	return auth.DataConn(ctx, raw, network, listener.Crypt, false)
}

func relayClientLink(ctx context.Context, left, right net.Conn, network string) {
	closeBoth := sync.OnceFunc(func() {
		_ = left.Close()
		_ = right.Close()
	})
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	defer closeBoth()

	var directions sync.WaitGroup
	for _, pair := range [][2]net.Conn{{left, right}, {right, left}} {
		directions.Go(func() {
			dst, src := pair[0], pair[1]
			if network == common.CONN_TCP {
				if _, err := io.Copy(dst, src); err == nil {
					if half, ok := dst.(interface{ CloseWrite() error }); ok && half.CloseWrite() == nil {
						return
					}
				}
			} else {
				copyClientLinkDatagrams(dst, src)
			}
			closeBoth()
		})
	}
	directions.Wait()
}

func copyClientLinkDatagrams(dst, src net.Conn) {
	buffer := common.BufPool.Get()
	defer common.BufPool.Put(buffer)
	for {
		n, err := src.Read(buffer)
		if err != nil {
			return
		}
		if _, err := dst.Write(buffer[:n]); err != nil {
			return
		}
	}
}
