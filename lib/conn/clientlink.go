package conn

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"github.com/mcmy/nps2/lib/rate"
	"io"
	"net"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/crypt"
)

const (
	ClientLinkCapability = "clientlink-v1"
	ClientLinkListen     = "clientlink-listen"
	ClientLinkDial       = "clientlink-dial"
	ClientLinkTimeout    = 10 * time.Second
	ClientLinkUDPIdle    = 2 * time.Minute
)

type ClientLinkListener struct {
	Ingress  []rate.Budget `json:",omitempty"`
	Token    string
	IP       string
	Port     int
	Protocol string
	Crypt    bool
}

type ClientLinkTarget struct {
	Ingress []rate.Budget `json:",omitempty"`
	Port    int
	Network string
	Crypt   bool
}

type ClientLinkSource struct {
	Token   string
	Network string
	Remote  string
}

var ErrClientLinkPortInUse = errors.New("监听端口已被占用")
var ErrClientLinkAddressUnavailable = errors.New("本机无法绑定指定的监听地址")

type ClientLinkStatus struct {
	Code  string `json:",omitempty"`
	Error string
}

func ClientLinkNetworkAllowed(protocol, network string) bool {
	return (network == common.CONN_TCP || network == common.CONN_UDP) &&
		(protocol == network || protocol == common.CONN_ALL)
}

func ClientLinkAddress(ip string, port int) (string, error) {
	if ip == "" {
		ip = "127.0.0.1"
	}
	if net.ParseIP(ip) == nil || port < 1 || port > 65535 {
		return "", errors.New("invalid clientlink IP address or port")
	}
	return net.JoinHostPort(ip, strconv.Itoa(port)), nil
}

type ClientLinkAuth struct {
	key       []byte
	challenge [sha256.Size]byte
}

func ClientLinkSessionKey(vkey, serverUUID string) []byte {
	return crypt.GetHMAC(vkey, []byte(ClientLinkCapability), []byte(serverUUID))
}

func CloseClientLinkOnDone(ctx context.Context, raw net.Conn) func() bool {
	return context.AfterFunc(ctx, func() {
		_ = closeClientLinkStream(raw)
	})
}

func closeClientLinkStream(raw net.Conn) error {
	if quic, ok := raw.(*QuicStreamConn); ok {
		_ = quic.SetWriteDeadline(time.Now())
		quic.stream.CancelRead(0)
	}
	return raw.Close()
}

// ChallengeClientLink supplies a fresh nonce for authenticating a request and
// response on a single stream of an authenticated NPC session.
func ChallengeClientLink(c net.Conn, key []byte) (*ClientLinkAuth, error) {
	a := &ClientLinkAuth{key: key}
	if _, err := rand.Read(a.challenge[:]); err != nil {
		return nil, err
	}
	n, err := c.Write(a.challenge[:])
	if err != nil {
		return nil, err
	}
	if n != len(a.challenge) {
		return nil, io.ErrShortWrite
	}
	return a, nil
}

func ReadClientLinkChallenge(c net.Conn, key []byte) (*ClientLinkAuth, error) {
	a := &ClientLinkAuth{key: key}
	if _, err := io.ReadFull(c, a.challenge[:]); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *ClientLinkAuth) mac(kind string, content []byte) []byte {
	h := hmac.New(sha256.New, a.key)
	h.Write(a.challenge[:])
	h.Write([]byte(kind))
	h.Write([]byte{0})
	h.Write(content)
	return h.Sum(nil)
}

func (a *ClientLinkAuth) Send(c net.Conn, kind string, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	b, err := GetLenBytes(append(a.mac(kind, payload), payload...))
	if err != nil {
		return err
	}
	n, err := c.Write(b)
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}

func (a *ClientLinkAuth) Receive(c net.Conn, kind string, value any) error {
	s := NewConn(c)
	n, err := s.GetLen()
	if err != nil {
		return err
	}
	if n <= sha256.Size || n > 2048 {
		return errors.New("invalid clientlink message length")
	}
	data, err := s.GetShortContent(n)
	if err != nil {
		return err
	}
	payload := data[sha256.Size:]
	if !hmac.Equal(data[:sha256.Size], a.mac(kind, payload)) {
		return errors.New("clientlink authentication failed")
	}
	return json.Unmarshal(payload, value)
}

func (a *ClientLinkAuth) SendStatus(c net.Conn, kind string, result error) error {
	var status ClientLinkStatus
	if result != nil {
		status.Error = result.Error()
		if kind == ClientLinkListen {
			switch {
			case errors.Is(result, syscall.EADDRINUSE), runtime.GOOS == "windows" && errors.Is(result, syscall.Errno(10048)): // WSAEADDRINUSE
				status.Code = "address_in_use"
			case errors.Is(result, syscall.EADDRNOTAVAIL), runtime.GOOS == "windows" && errors.Is(result, syscall.Errno(10049)): // WSAEADDRNOTAVAIL
				status.Code = "address_unavailable"
			}
		}
	}
	return a.Send(c, kind+"-result", status)
}

func (a *ClientLinkAuth) ReceiveStatus(c net.Conn, kind string) error {
	var status ClientLinkStatus
	if err := a.Receive(c, kind+"-result", &status); err != nil {
		return err
	}
	switch status.Code {
	case "address_in_use":
		return ErrClientLinkPortInUse
	case "address_unavailable":
		return ErrClientLinkAddressUnavailable
	}
	if status.Error != "" {
		return errors.New(status.Error)
	}
	return nil
}

// ClientLinkDataConn applies hop TLS when enabled and exposes either datagrams
// or a TCP byte stream with a logical half-close.
func (a *ClientLinkAuth) DataConn(ctx context.Context, raw net.Conn, network string, encrypted, server bool) (net.Conn, error) {
	return a.dataConn(ctx, raw, network, encrypted, server, ClientLinkUDPIdle)
}

func (a *ClientLinkAuth) dataConn(ctx context.Context, raw net.Conn, network string, encrypted, server bool, udpIdle time.Duration) (net.Conn, error) {
	stream := raw
	if encrypted {
		if server {
			stream = crypt.NewTlsServerConn(stream)
		} else {
			stream = crypt.NewTlsClientConn(stream)
		}
		tlsStream := stream.(*tls.Conn)
		if err := tlsStream.HandshakeContext(ctx); err != nil {
			return nil, err
		}
		if err := a.confirmTLS(tlsStream, server); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	_ = stream.SetDeadline(time.Time{})
	transport := &clientLinkStream{Conn: stream, raw: raw}
	if network == common.CONN_UDP {
		return newClientLinkUDP(transport, udpIdle), nil
	}
	return &clientLinkTCP{Conn: transport, writer: WrapFramed(transport)}, nil
}

func (a *ClientLinkAuth) confirmTLS(stream *tls.Conn, server bool) error {
	state := stream.ConnectionState()
	binding, err := state.ExportKeyingMaterial("EXPORTER-NPS-clientlink", a.challenge[:], sha256.Size)
	if err != nil {
		return err
	}
	serverProof := a.mac("tls-server", binding)
	clientProof := a.mac("tls-client", binding)
	readProof := func(want []byte) error {
		var got [sha256.Size]byte
		if _, err := io.ReadFull(stream, got[:]); err != nil {
			return err
		}
		if !hmac.Equal(got[:], want) {
			return errors.New("clientlink TLS channel authentication failed")
		}
		return nil
	}
	if server {
		if _, err := stream.Write(serverProof); err != nil {
			return err
		}
		return readProof(clientProof)
	}
	if err := readProof(serverProof); err != nil {
		return err
	}
	_, err = stream.Write(clientProof)
	return err
}

type clientLinkStream struct {
	net.Conn
	raw net.Conn
}

func (c *clientLinkStream) Close() error {
	return closeClientLinkStream(c.raw)
}

// A zero-size frame marks a TCP write EOF without closing the underlying mux
// stream. UDP uses FramedConn separately, where zero means an empty datagram.
type clientLinkTCP struct {
	net.Conn
	readMu        sync.Mutex
	readRemaining int
	readEOF       bool
	writeMu       sync.Mutex
	writeClosed   bool
	writer        *FramedConn
}

func (c *clientLinkTCP) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if c.readEOF {
		return 0, io.EOF
	}
	if c.readRemaining == 0 {
		var header [2]byte
		if _, err := io.ReadFull(c.Conn, header[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return 0, io.ErrUnexpectedEOF
			}
			return 0, err
		}
		c.readRemaining = int(binary.BigEndian.Uint16(header[:]))
		if c.readRemaining == 0 {
			c.readEOF = true
			return 0, io.EOF
		}
	}
	n, err := io.ReadFull(c.Conn, p[:min(len(p), c.readRemaining)])
	c.readRemaining -= n
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func (c *clientLinkTCP) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.writeClosed {
		return 0, io.ErrClosedPipe
	}

	var written int
	for len(p) > 0 {
		n, err := c.writer.Write(p[:min(len(p), MaxFramePayload)])
		written += n
		if err != nil {
			return written, err
		}
		p = p[n:]
	}
	return written, nil
}

func (c *clientLinkTCP) CloseWrite() error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.writeClosed {
		return nil
	}
	c.writeClosed = true
	_, err := c.writer.Write(nil)
	return err
}
