package bridge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/lib/mux"
	"github.com/quic-go/quic-go"
)

var ErrClientLinkOffline = errors.New("client is offline")

type clientLinkSession struct {
	tunnel     any
	key        []byte
	credential [sha256.Size]byte
	uuid       string
	network    conn.ClientLinkNetworkID
}

func (s *clientLinkSession) open(ctx context.Context) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch t := s.tunnel.(type) {
	case *mux.Mux:
		return t.NewConnContext(ctx)
	case *quic.Conn:
		stream, err := t.OpenStreamSync(ctx)
		if err != nil {
			return nil, err
		}
		return conn.NewQuicStreamConn(stream, t), nil
	default:
		return nil, errors.New("invalid clientlink session")
	}
}

type clientLinkLease struct {
	ctx        context.Context
	taskID     int
	session    *clientLinkSession
	clientID   int
	target     *clientLinkSession
	targetID   int
	targetPort int
	route      file.ClientLinkRoute
	listener   conn.ClientLinkListener
	relay      func(context.Context, net.Conn, string, string)

	mu     sync.Mutex
	active bool
	wg     sync.WaitGroup
}

type clientLinkLeaseKey struct{}

func (l *clientLinkLease) admit() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active || l.ctx.Err() != nil {
		return false
	}
	l.wg.Add(1)
	return true
}

func (s *Bridge) clientLinkSession(id int) (*clientLinkSession, error) {
	record, err := file.GetDb().GetClient(id)
	if err != nil || id <= 0 || record.NoStore || record.NoDisplay || !record.Status {
		return nil, fmt.Errorf("client %d is unavailable", id)
	}
	value, ok := s.Client.Load(id)
	if !ok {
		return nil, fmt.Errorf("client %d: %w", id, ErrClientLinkOffline)
	}
	session, err := value.(*Client).uniqueClientLinkSession()
	if err != nil {
		return nil, err
	}
	if session.credential != sha256.Sum256([]byte(record.VerifyKey)) {
		return nil, fmt.Errorf("client %d credential changed", id)
	}
	return session, nil
}

// CheckClientLinkRoute validates the final route against current lease
// reservations when both endpoints are known. Offline or legacy clients can
// still be saved. The runtime repeats this check before it binds a listener.
func (s *Bridge) CheckClientLinkRoute(t *file.Tunnel) error {
	if t == nil || t.Client == nil || t.Mode != file.ModeClientLink {
		return errors.New("invalid clientlink tunnel")
	}
	source, err := s.clientLinkSession(t.Client.Id)
	if err != nil {
		return nil
	}
	target, err := s.clientLinkSession(t.TargetClientId)
	if err != nil {
		return nil
	}
	s.clientLinkRouteMu.Lock()
	defer s.clientLinkRouteMu.Unlock()
	return s.checkClientLinkRouteLocked(makeClientLinkRoute(t, source, target), t.Id)
}

func makeClientLinkRoute(t *file.Tunnel, source, target *clientLinkSession) file.ClientLinkRoute {
	return file.NewClientLinkRoute(t, source.clientLinkNetwork(t.Client.Id), target.clientLinkNetwork(t.TargetClientId))
}

func (s *clientLinkSession) clientLinkNetwork(id int) string {
	if s.network == (conn.ClientLinkNetworkID{}) {
		return "client:" + strconv.Itoa(id)
	}
	return "network:" + string(s.network[:])
}

func (s *Bridge) checkClientLinkRouteLocked(route file.ClientLinkRoute, skipTaskID int) error {
	var routes []file.ClientLinkRoute
	s.clientLinks.Range(func(_, value any) bool {
		lease := value.(*clientLinkLease)
		if skipTaskID == 0 || lease.taskID != skipTaskID {
			routes = append(routes, lease.route)
		}
		return true
	})
	return file.CheckClientLinkRoute(route, routes)
}

func (s *Bridge) reserveClientLinkRoute(lease *clientLinkLease) error {
	s.clientLinkRouteMu.Lock()
	defer s.clientLinkRouteMu.Unlock()
	if err := s.checkClientLinkRouteLocked(lease.route, 0); err != nil {
		return err
	}
	s.clientLinks.Store(lease.listener.Token, lease)
	return nil
}

func (s *Bridge) releaseClientLinkRoute(lease *clientLinkLease) {
	s.clientLinkRouteMu.Lock()
	defer s.clientLinkRouteMu.Unlock()
	s.clientLinks.Delete(lease.listener.Token)
}

// Watch both ends of a lease so its streams cannot outlive a node change or
// become ambiguous when another NPC connects with either credential.
func (s *Bridge) watchClientLinkLease(ctx context.Context, lease *clientLinkLease, cancel context.CancelFunc) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.checkClientLinkLease(lease); err != nil {
				cancel()
				return
			}
		}
	}
}

func (s *Bridge) checkClientLinkLease(lease *clientLinkLease) error {
	source, err := s.clientLinkSession(lease.clientID)
	if err != nil {
		return err
	}
	target, err := s.clientLinkSession(lease.targetID)
	if err != nil {
		return err
	}
	if source != lease.session || target != lease.target {
		return errors.New("clientlink session changed")
	}
	return nil
}

func (s *Bridge) RunClientLink(ctx context.Context, t *file.Tunnel, ready func(), relay func(context.Context, net.Conn, string, string)) error {
	if t == nil || t.Client == nil || t.Mode != file.ModeClientLink || relay == nil {
		return errors.New("invalid clientlink tunnel")
	}
	session, err := s.clientLinkSession(t.Client.Id)
	if err != nil {
		return err
	}
	target, err := s.clientLinkSession(t.TargetClientId)
	if err != nil {
		return err
	}
	targetClient, err := file.GetDb().GetClient(t.TargetClientId)
	if err != nil {
		return err
	}
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return err
	}

	leaseCtx, cancel := context.WithCancel(ctx)
	lease := &clientLinkLease{
		taskID:     t.Id,
		session:    session,
		clientID:   t.Client.Id,
		target:     target,
		targetID:   t.TargetClientId,
		targetPort: t.ClientLinkTargetPort(),
		route:      makeClientLinkRoute(t, session, target),
		listener: conn.ClientLinkListener{
			Token:    hex.EncodeToString(token[:]),
			IP:       t.ServerIp,
			Port:     t.Port,
			Ingress:  t.ClientLinkIngress(targetClient),
			Protocol: t.LinkProtocol,
			Crypt:    t.LinkCrypt,
		},
		relay: relay,
	}
	lease.ctx = context.WithValue(leaseCtx, clientLinkLeaseKey{}, lease)
	if err := s.reserveClientLinkRoute(lease); err != nil {
		cancel()
		return err
	}
	defer s.releaseClientLinkRoute(lease)
	defer func() {
		cancel()
		lease.mu.Lock()
		lease.active = false
		lease.mu.Unlock()
		lease.wg.Wait()
	}()

	setup, finish := context.WithTimeout(ctx, conn.ClientLinkTimeout)
	defer finish()
	raw, err := session.open(setup)
	if err != nil {
		return err
	}
	defer raw.Close()
	stop := conn.CloseClientLinkOnDone(lease.ctx, raw)
	defer stop()

	auth, err := beginClientLinkCommand(raw, session.key, conn.ClientLinkListen)
	if err != nil {
		return err
	}
	// A can open data streams immediately after writing its bind response.
	// Its lease token is known only after the authenticated listener command.
	lease.mu.Lock()
	lease.active = true
	lease.mu.Unlock()
	if err := auth.Send(raw, conn.ClientLinkListen, lease.listener); err != nil {
		return err
	}
	if err := auth.ReceiveStatus(raw, conn.ClientLinkListen); err != nil {
		return err
	}
	finish()
	_ = raw.SetDeadline(time.Time{})
	if err := s.checkClientLinkLease(lease); err != nil {
		return err
	}
	go s.watchClientLinkLease(lease.ctx, lease, cancel)
	if ready != nil {
		ready()
	}

	var end [1]byte
	_, err = raw.Read(end[:])
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		return errors.New("unexpected clientlink listener data")
	}
	return err
}

func (s *Bridge) DialClientLinkTarget(ctx context.Context, t *file.Tunnel, network string) (net.Conn, error) {
	if t == nil || t.Client == nil || t.Mode != file.ModeClientLink || !conn.ClientLinkNetworkAllowed(t.LinkProtocol, network) {
		return nil, errors.New("invalid clientlink target network")
	}
	lease, ok := ctx.Value(clientLinkLeaseKey{}).(*clientLinkLease)
	if !ok || lease.taskID != t.Id || lease.clientID != t.Client.Id || lease.targetID != t.TargetClientId {
		return nil, errors.New("clientlink lease unavailable")
	}
	if err := s.checkClientLinkLease(lease); err != nil {
		return nil, err
	}
	session := lease.target
	setup, finish := context.WithTimeout(ctx, conn.ClientLinkTimeout)
	defer finish()
	raw, err := session.open(setup)
	if err != nil {
		return nil, err
	}
	stop := conn.CloseClientLinkOnDone(ctx, raw)
	defer stop()

	target, err := dialClientLinkTarget(setup, raw, session.key, conn.ClientLinkTarget{
		Ingress: lease.listener.Ingress,
		Port:    lease.targetPort,
		Network: network,
		Crypt:   lease.listener.Crypt,
	})
	if err != nil {
		_ = raw.Close()
		return nil, err
	}
	return target, nil
}

func beginClientLinkCommand(raw net.Conn, key []byte, kind string) (*conn.ClientLinkAuth, error) {
	_ = raw.SetDeadline(time.Now().Add(conn.ClientLinkTimeout))
	if _, err := conn.NewConn(raw).SendInfo(&conn.Link{ConnType: kind}, ""); err != nil {
		return nil, err
	}
	return conn.ReadClientLinkChallenge(raw, key)
}

func dialClientLinkTarget(ctx context.Context, raw net.Conn, key []byte, target conn.ClientLinkTarget) (net.Conn, error) {
	auth, err := beginClientLinkCommand(raw, key, conn.ClientLinkDial)
	if err != nil {
		return nil, err
	}
	if err := auth.Send(raw, conn.ClientLinkDial, target); err != nil {
		return nil, err
	}
	if err := auth.ReceiveStatus(raw, conn.ClientLinkDial); err != nil {
		return nil, err
	}
	return auth.DataConn(ctx, raw, target.Network, target.Crypt, true)
}

func (s *Bridge) handleClientLinkSource(raw net.Conn, id int, session *clientLinkSession) {
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(conn.ClientLinkTimeout))
	auth, err := conn.ChallengeClientLink(raw, session.key)
	if err != nil {
		return
	}

	var request conn.ClientLinkSource
	if err := auth.Receive(raw, common.WORK_CLIENT_LINK, &request); err != nil {
		return
	}
	value, ok := s.clientLinks.Load(request.Token)
	if !ok {
		return
	}
	lease := value.(*clientLinkLease)
	if id != lease.clientID || session != lease.session ||
		!conn.ClientLinkNetworkAllowed(lease.listener.Protocol, request.Network) {
		return
	}
	if err := s.checkClientLinkLease(lease); err != nil {
		return
	}
	if _, err := netip.ParseAddrPort(request.Remote); err != nil {
		return
	}
	if err := s.verifyLinkRemote(request.Remote); err != nil {
		_ = auth.SendStatus(raw, common.WORK_CLIENT_LINK, err)
		return
	}
	if !lease.admit() {
		return
	}
	defer lease.wg.Done()
	stop := conn.CloseClientLinkOnDone(lease.ctx, raw)
	defer stop()
	if err := auth.SendStatus(raw, common.WORK_CLIENT_LINK, nil); err != nil {
		return
	}
	source, err := auth.DataConn(lease.ctx, raw, request.Network, lease.listener.Crypt, true)
	if err != nil {
		return
	}
	defer source.Close()
	lease.relay(lease.ctx, source, request.Network, request.Remote)
}
