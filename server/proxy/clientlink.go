package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/lib/logs"
	"github.com/mcmy/nps2/lib/rate"
)

type ClientLinkBridge interface {
	RunClientLink(ctx context.Context, task *file.Tunnel, ready func(), relay func(context.Context, net.Conn, string, string)) error
	CheckClientLinkRoute(*file.Tunnel) error
	DialClientLinkTarget(ctx context.Context, task *file.Tunnel, network string) (net.Conn, error)
}

// ClientLinkServer manages an NPC listener and relays its traffic through NPS.
type ClientLinkServer struct {
	bridge  ClientLinkBridge
	task    *file.Tunnel
	limiter *rate.Rate
	ctx     context.Context
	cancel  context.CancelFunc
	ready   atomic.Bool
	cycle   atomic.Bool

	// Only an edit stages a listener. Its data streams wait for the edit to commit.
	firstBind         chan error
	firstOnce         sync.Once
	allowReleaseRetry bool
	committed         chan struct{}

	mu        sync.Mutex
	serveDone chan struct{}
}

const (
	clientLinkRetryInterval = time.Second
	clientLinkMaxRetry      = 8 * time.Second
)

func NewClientLinkServer(bridge ClientLinkBridge, task *file.Tunnel) *ClientLinkServer {
	ctx, cancel := context.WithCancel(context.Background())
	return &ClientLinkServer{
		bridge:  bridge,
		task:    task,
		limiter: rate.NewRate(int64(task.LinkRateLimit) * 1024),
		ctx:     ctx,
		cancel:  cancel,
	}
}

func (s *ClientLinkServer) Start() error {
	if err := s.Prepare(); err != nil {
		return err
	}
	return s.Serve()
}

func (s *ClientLinkServer) Prepare() error {
	if s.ctx.Err() != nil {
		return net.ErrClosed
	}
	if err := s.task.ValidateClientLink(); err != nil {
		return err
	}
	db := file.GetDb()
	if _, _, err := db.GetClientLinkClients(s.task); err != nil {
		return err
	}
	if err := db.CheckClientLinkRoute(s.task); err != nil {
		return err
	}
	return s.bridge.CheckClientLinkRoute(s.task)
}

// Stage starts a candidate and waits for its first authenticated bind result.
func (s *ClientLinkServer) Stage(ctx context.Context, allowReleaseRetry bool) error {
	s.allowReleaseRetry = allowReleaseRetry
	s.firstBind = make(chan error, 1)
	s.committed = make(chan struct{})
	go func() { _ = s.Serve() }()
	select {
	case err := <-s.firstBind:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *ClientLinkServer) Commit() { close(s.committed) }

func (s *ClientLinkServer) reportBind(err error) {
	if s.firstBind != nil {
		s.firstOnce.Do(func() { s.firstBind <- err })
	}
}

func (s *ClientLinkServer) RouteCycle() bool { return s.cycle.Load() }

func (s *ClientLinkServer) Serve() error {
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		return net.ErrClosed
	}
	if s.serveDone != nil {
		s.mu.Unlock()
		return errors.New("clientlink service already started")
	}
	s.serveDone = make(chan struct{})
	s.mu.Unlock()
	defer close(s.serveDone)

	var lastError string
	retry := clientLinkRetryInterval
	for s.ctx.Err() == nil {
		_, _, err := s.allowedClients()
		if err == nil {
			var wasReady bool
			wasReady, err = s.runLease()
			if wasReady {
				lastError = ""
				retry = clientLinkRetryInterval
			}
		}
		if s.ctx.Err() != nil {
			return nil
		}
		s.cycle.Store(errors.Is(err, file.ErrClientLinkRouteCycle))
		// Closing the old bridge stream can precede the NPC releasing its
		// socket. Allow one retry when rebinding an overlapping listener.
		if s.allowReleaseRetry && errors.Is(err, conn.ErrClientLinkPortInUse) {
			s.allowReleaseRetry = false
		} else {
			s.reportBind(err)
		}
		if err != nil && err.Error() != lastError {
			lastError = err.Error()
			retry = clientLinkRetryInterval
			logs.Debug("clientlink task %d listener: %v", s.task.Id, err)
		}
		select {
		case <-s.ctx.Done():
		case <-time.After(retry):
		}
		retry = min(2*retry, clientLinkMaxRetry)
	}
	return nil
}

func (s *ClientLinkServer) runLease() (bool, error) {
	ctx, cancel := context.WithCancel(s.ctx)
	monitored := make(chan struct{})
	go func() {
		defer close(monitored)
		ticker := time.NewTicker(clientLinkRetryInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, _, err := s.allowedClients(); err != nil {
					s.ready.Store(false)
					cancel()
					return
				}
			}
		}
	}()
	err := s.bridge.RunClientLink(ctx, s.task, func() {
		s.cycle.Store(false)
		s.ready.Store(ctx.Err() == nil)
		s.reportBind(ctx.Err())
	}, s.relay)
	wasReady := s.ready.Swap(false)
	cancel()
	<-monitored
	return wasReady, err
}

func (s *ClientLinkServer) Running() bool {
	return s.ctx.Err() == nil && s.ready.Load()
}

func (s *ClientLinkServer) Close() error {
	s.cancel()
	s.limiter.Stop()
	s.mu.Lock()
	done := s.serveDone
	s.mu.Unlock()
	if done != nil {
		<-done
	}
	return nil
}

func (s *ClientLinkServer) allowedClients() (source, target *file.Client, err error) {
	now := time.Now()
	if err = checkClientLinkFlow(s.task.Flow, "Task", now); err != nil {
		return nil, nil, err
	}
	source, target, err = file.GetDb().GetClientLinkClients(s.task)
	if err != nil {
		return nil, nil, err
	}
	if !source.Status {
		return nil, nil, fmt.Errorf("source client %d unavailable", s.task.Client.Id)
	}
	if !target.Status {
		return nil, nil, fmt.Errorf("target client %d unavailable", s.task.TargetClientId)
	}
	if err = checkClientLinkFlow(source.Flow, "Source client", now); err != nil {
		return nil, nil, err
	}
	if err = checkClientLinkFlow(target.Flow, "Target client", now); err != nil {
		return nil, nil, err
	}
	return source, target, nil
}

func checkClientLinkFlow(flow *file.Flow, label string, now time.Time) error {
	if flow == nil {
		return fmt.Errorf("%s: flow configuration unavailable", label)
	}
	flow.RLock()
	defer flow.RUnlock()
	return conn.CheckFlowLimits(flow, label, now)
}

func (s *ClientLinkServer) relay(ctx context.Context, incoming net.Conn, network, remote string) {
	defer func() { _ = incoming.Close() }()
	if s.committed != nil {
		select {
		case <-s.committed:
		case <-ctx.Done():
			return
		}
	}
	if ctx.Err() != nil || !conn.ClientLinkNetworkAllowed(s.task.LinkProtocol, network) {
		return
	}
	source, target, err := s.allowedClients()
	if err != nil {
		return
	}
	if IsIPBlacklisted(remote, source) {
		return
	}
	if !source.GetConn() {
		return
	}
	defer source.CutConn()
	if !target.GetConn() {
		return
	}
	defer target.CutConn()
	s.task.AddConn()
	defer s.task.CutConn()

	outgoing, err := s.bridge.DialClientLinkTarget(ctx, s.task, network)
	if err != nil {
		logs.Trace("clientlink task %d dial target %d: %v", s.task.Id, target.Id, err)
		return
	}
	udp := network == common.CONN_UDP
	policy := []rate.Budget{source.LocalIngressBudget(), target.LocalIngressBudget()}
	incoming = rate.ServerIngress.Wrap(incoming, policy, false, udp)
	outgoing = rate.ServerIngress.Wrap(outgoing, policy, false, udp)
	defer outgoing.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() {
		_ = incoming.Close()
		_ = outgoing.Close()
	})
	defer stop()

	limits := [...]*rate.Rate{source.Rate, target.Rate, s.limiter}
	flows := [...]*file.Flow{s.task.Flow, source.Flow, target.Flow}
	var done sync.WaitGroup
	done.Add(2)
	transfer := func(dst, src net.Conn, towardTarget bool) {
		defer done.Done()
		err := copyClientLink(ctx, dst, src, udp, towardTarget, limits, flows)
		if errors.Is(err, io.EOF) && !udp {
			if half, ok := dst.(interface{ CloseWrite() error }); ok && half.CloseWrite() == nil {
				return
			}
		}
		cancel()
	}
	go transfer(outgoing, incoming, true)
	transfer(incoming, outgoing, false)
	done.Wait()
}

func clientLinkTCPChunk(size int, limits [3]*rate.Rate) int {
	for _, limiter := range limits {
		size = min(size, limiter.StreamChunk())
	}
	return size
}

func copyClientLink(ctx context.Context, dst io.Writer, src io.Reader, udp, towardTarget bool, limits [3]*rate.Rate, flows [3]*file.Flow) error {
	buf := common.BufPool.Get()
	defer common.BufPool.Put(buf)
	for ctx.Err() == nil {
		readSize := len(buf)
		if !udp {
			readSize = clientLinkTCPChunk(common.PoolSizeCopy, limits)
		}
		n, readErr := src.Read(buf[:readSize])
		if udp {
			if readErr != nil {
				return readErr
			}
			if err := writeClientLink(ctx, dst, buf[:n], towardTarget, limits, flows); err != nil {
				return err
			}
			continue
		}
		for data := buf[:n]; len(data) > 0; {
			// A live limit can change while the previous read is blocked.
			size := clientLinkTCPChunk(len(data), limits)
			if err := writeClientLink(ctx, dst, data[:size], towardTarget, limits, flows); err != nil {
				return err
			}
			data = data[size:]
		}
		if readErr != nil {
			return readErr
		}
	}
	return ctx.Err()
}

func writeClientLink(ctx context.Context, dst io.Writer, data []byte, towardTarget bool, limits [3]*rate.Rate, flows [3]*file.Flow) error {
	n := len(data)
	for i, limiter := range limits {
		if err := limiter.GetContext(ctx, int64(n)); err != nil {
			for _, charged := range limits[:i] {
				charged.ReturnBucket(int64(n))
			}
			return err
		}
	}
	written, err := dst.Write(data)
	if written < n {
		for _, limiter := range limits {
			limiter.ReturnBucket(int64(n - written))
		}
	}
	taskFlow, sourceFlow, targetFlow := flows[0], flows[1], flows[2]
	count := int64(written)
	if towardTarget {
		taskFlow.Add(count, 0)
		sourceFlow.Add(0, count)
		targetFlow.Add(count, 0)
	} else {
		taskFlow.Add(0, count)
		sourceFlow.Add(count, 0)
		targetFlow.Add(0, count)
	}
	now := time.Now()
	for i, label := range [3]string{"Task", "Source client", "Target client"} {
		if limitErr := checkClientLinkFlow(flows[i], label, now); limitErr != nil {
			return limitErr
		}
	}
	if err != nil {
		return err
	}
	if written != n {
		return io.ErrShortWrite
	}
	return nil
}
