// Package pmux shares a TCP listener between bridge transports and HTTP services.
package pmux

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/crypt"
	"github.com/mcmy/nps2/lib/logs"
)

const (
	HTTP_GET        = 716984
	HTTP_POST       = 807983
	HTTP_HEAD       = 726965
	HTTP_PUT        = 808585
	HTTP_DELETE     = 686976
	HTTP_CONNECT    = 677978
	HTTP_OPTIONS    = 798084
	HTTP_TRACE      = 848265
	CLIENT          = 848384
	ACCEPT_TIME_OUT = 10 * time.Second
)

type listeners struct {
	clientTCP, clientTLS, clientWS, clientWSS *PortListener
	http, https, manager                      *PortListener
}

type PortMux struct {
	net.Listener
	addr                    net.TCPAddr
	managerHost, clientHost string
	mu                      sync.Mutex
	listeners               listeners
	pending                 map[net.Conn]struct{}
	acceptDone              chan struct{}
	closed                  bool
}

func NewPortMux(port int, managerHost, clientHost string) *PortMux {
	p, err := Listen(port, managerHost, clientHost, nil)
	if err != nil {
		logs.Error("start shared listener: %v", err)
	}
	return p
}

// Listen sets up the routes before accepting connections on the shared port.
func Listen(port int, managerHost, clientHost string, configure func(*PortMux)) (*PortMux, error) {
	return ListenTCP(net.TCPAddr{IP: net.IPv4zero, Port: port}, managerHost, clientHost, configure)
}

// ListenTCP sets up the routes and binds the shared socket to addr.
func ListenTCP(addr net.TCPAddr, managerHost, clientHost string, configure func(*PortMux)) (*PortMux, error) {
	p := &PortMux{addr: addr, managerHost: managerHost, clientHost: clientHost}
	if configure != nil {
		configure(p)
	}
	if err := p.Start(); err != nil {
		_ = p.Close()
		return nil, err
	}
	return p, nil
}

func (p *PortMux) Start() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return net.ErrClosed
	}
	if p.Listener != nil {
		return errors.New("shared listener already started")
	}
	sock, err := net.ListenTCP("tcp", &p.addr)
	if err != nil {
		return err
	}
	p.Listener = sock
	p.pending = make(map[net.Conn]struct{})
	p.acceptDone = make(chan struct{})
	go p.serve(sock, p.acceptDone)
	return nil
}

func (p *PortMux) Addr() net.Addr {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.Listener == nil {
		return nil
	}
	return p.Listener.Addr()
}

func (p *PortMux) serve(listener net.Listener, done chan<- struct{}) {
	defer close(done)
	for {
		c, err := listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				logs.Warn("accept shared listener: %v", err)
			}
			_ = p.close()
			return
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			_ = c.Close()
			return
		}
		p.pending[c] = struct{}{}
		p.mu.Unlock()
		go p.process(c)
	}
}

// claim transfers ownership from the mux to the sublistener's caller.
func (p *PortMux) claim(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.pending[c]; ok {
		delete(p.pending, c)
		return true
	}
	return false
}

func (p *PortMux) discard(c net.Conn) {
	if p.claim(c) {
		_ = c.Close()
	}
}

func (p *PortMux) process(c net.Conn) {
	if c == nil {
		return
	}
	handedOff := false
	defer func() {
		if !handedOff {
			p.discard(c)
		}
	}()
	if err := c.SetReadDeadline(time.Now().Add(ACCEPT_TIME_OUT)); err != nil {
		return
	}
	prefix := make([]byte, 3)
	if _, err := io.ReadFull(c, prefix); err != nil {
		return
	}
	p.mu.Lock()
	routes := p.listeners
	p.mu.Unlock()
	var target *PortListener
	switch common.BytesToNum(prefix) {
	case HTTP_CONNECT, HTTP_DELETE, HTTP_GET, HTTP_HEAD, HTTP_OPTIONS, HTTP_POST, HTTP_PUT, HTTP_TRACE:
		target, prefix = p.routeHTTP(c, prefix, routes)
	case CLIENT:
		target = routes.clientTCP
	default:
		target, prefix = p.routeTLS(c, prefix, routes)
	}
	if target == nil {
		return
	}
	if err := c.SetReadDeadline(time.Time{}); err != nil {
		return
	}
	timer := time.NewTimer(ACCEPT_TIME_OUT)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-target.done:
	case target.connCh <- newPortConn(c, prefix):
		// The listener's Accept call claims or discards the connection.
		handedOff = true
	}
}

func (p *PortMux) routeHTTP(c net.Conn, prefix []byte, routes listeners) (*PortListener, []byte) {
	var single *PortListener
	count := 0
	for _, l := range []*PortListener{routes.http, routes.manager, routes.clientWS} {
		if l != nil {
			single = l
			count++
		}
	}
	if count <= 1 {
		return single, prefix
	}

	r := bufio.NewReader(c)
	var request bytes.Buffer
	request.Write(prefix)
	lineStart := 0
	for {
		fragment, err := r.ReadSlice('\n')
		request.Write(fragment)
		if request.Len() > http.DefaultMaxHeaderBytes {
			return nil, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return nil, nil
		}
		line := request.Bytes()[lineStart:]
		lineStart = request.Len()
		host, found := parseHostHeader(line)
		if !found && !bytes.Equal(line, []byte("\r\n")) && !bytes.Equal(line, []byte("\n")) {
			continue
		}
		target := routes.http
		if found {
			host = common.GetIpByAddr(host)
			if host == p.managerHost && routes.manager != nil {
				target = routes.manager
			} else if host == p.clientHost && routes.clientWS != nil {
				target = routes.clientWS
			}
		}
		buffered, _ := r.Peek(r.Buffered())
		request.Write(buffered)
		return target, request.Bytes()
	}
}

func (p *PortMux) routeTLS(c net.Conn, prefix []byte, routes listeners) (*PortListener, []byte) {
	switch {
	case routes.https != nil && routes.clientTLS != nil:
		hello, raw, err := crypt.ReadClientHello(c, prefix)
		if err == nil && hello != nil && (hello.ServerName == "" || hello.ServerName == p.clientHost) {
			return routes.clientTLS, raw
		}
		return routes.https, raw
	case routes.https != nil:
		return routes.https, prefix
	case routes.clientTLS != nil:
		return routes.clientTLS, prefix
	default:
		return routes.clientWSS, prefix
	}
}

func (p *PortMux) Close() error {
	err := p.close()
	p.mu.Lock()
	done := p.acceptDone
	p.mu.Unlock()
	if done != nil {
		<-done
	}
	return err
}

func (p *PortMux) close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return net.ErrClosed
	}
	p.closed = true
	routes, pending, sock := p.listeners, p.pending, p.Listener
	p.pending = nil
	p.mu.Unlock()

	var err error
	if sock != nil {
		err = sock.Close()
	}
	for _, l := range []*PortListener{routes.clientTCP, routes.clientTLS, routes.clientWS, routes.clientWSS, routes.http, routes.https, routes.manager} {
		if l != nil {
			_ = l.Close()
		}
	}
	for c := range pending {
		_ = c.Close()
	}
	return err
}

func parseHostHeader(line []byte) (string, bool) {
	const header = "host:"
	if len(line) < len(header) || !bytes.EqualFold(line[:len(header)], []byte(header)) {
		return "", false
	}
	return string(bytes.TrimSpace(line[len(header):])), true
}

func (p *PortMux) listener(slot **PortListener) net.Listener {
	p.mu.Lock()
	defer p.mu.Unlock()
	if *slot != nil && !(*slot).isClosed() {
		return *slot
	}
	l := NewPortListener(make(chan *PortConn), nil)
	l.mux = p
	if p.closed {
		_ = l.Close()
	}
	*slot = l
	return l
}

func (p *PortMux) GetClientListener() net.Listener {
	return p.listener(&p.listeners.clientTCP)
}

func (p *PortMux) GetClientTlsListener() net.Listener {
	return p.listener(&p.listeners.clientTLS)
}

func (p *PortMux) GetClientWsListener() net.Listener {
	return p.listener(&p.listeners.clientWS)
}

func (p *PortMux) GetClientWssListener() net.Listener {
	return p.listener(&p.listeners.clientWSS)
}

func (p *PortMux) GetHttpListener() net.Listener {
	return p.listener(&p.listeners.http)
}

func (p *PortMux) GetHttpsListener() net.Listener {
	return p.listener(&p.listeners.https)
}

func (p *PortMux) GetManagerListener() net.Listener {
	return p.listener(&p.listeners.manager)
}
