package proxy

import (
	"errors"
	"github.com/mcmy/nps2/lib/rate"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/lib/logs"
)

type Service interface {
	Start() error
	Close() error
}

// PreparedService separates binding sockets from the blocking serve loop. It
// lets callers report binding failures before an API operation is committed.
type PreparedService interface {
	Service
	Prepare() error
	Serve() error
}

type NetBridge interface {
	SendLinkInfo(clientId int, link *conn.Link, t *file.Tunnel) (target net.Conn, err error)
	IsServer() bool
	CliProcess(c *conn.Conn, tunnelType string)
}

// BaseServer struct
type BaseServer struct {
	Id              int
	Bridge          NetBridge
	Task            *file.Tunnel
	ErrorContent    []byte
	AllowLocalProxy bool
	sync.Mutex
}

func NewBaseServer(bridge NetBridge, task *file.Tunnel, allowLocalProxy bool) *BaseServer {
	return &BaseServer{
		Bridge:          bridge,
		Task:            task,
		ErrorContent:    nil,
		AllowLocalProxy: allowLocalProxy,
		Mutex:           sync.Mutex{},
	}
}

// FlowAdd add the flow
func (s *BaseServer) FlowAdd(in, out int64) {
	s.Lock()
	defer s.Unlock()
	s.Task.Flow.ExportFlow += out
	s.Task.Flow.InletFlow += in
}

// FlowAddHost change the flow
func (s *BaseServer) FlowAddHost(host *file.Host, in, out int64) {
	s.Lock()
	defer s.Unlock()
	host.Flow.ExportFlow += out
	host.Flow.InletFlow += in
}

// write fail bytes to the connection
func (s *BaseServer) writeConnFail(c net.Conn) {
	_, _ = c.Write([]byte(common.ConnectionFailBytes))
	_, _ = c.Write(s.ErrorContent)
}

// Auth check
func (s *BaseServer) Auth(r *http.Request, c *conn.Conn, u, p string, multiAccount, userAuth *file.MultiAccount) error {
	if !common.CheckAuth(r, u, p, file.GetAccountMap(multiAccount), file.GetAccountMap(userAuth)) {
		if c != nil {
			_, _ = c.Write([]byte(common.UnauthorizedBytes))
			_ = c.Close()
		}
		return errors.New("401 Unauthorized")
	}
	return nil
}

// CheckFlowAndConnNum check flow limit of the client ,and decrease the allowed num of client
func (s *BaseServer) CheckFlowAndConnNum(client *file.Client) error {
	if !client.Flow.TimeLimit.IsZero() && client.Flow.TimeLimit.Before(time.Now()) {
		return errors.New("service access expired")
	}
	if client.Flow.FlowLimit > 0 && (client.Flow.FlowLimit<<20) < (client.Flow.ExportFlow+client.Flow.InletFlow) {
		return errors.New("traffic limit exceeded")
	}
	if !client.GetConn() {
		return errors.New("connection limit exceeded")
	}
	return nil
}

// DownloadIngress attaches a live budget only when NPS owns the target socket.
func (s *BaseServer) DownloadIngress(policy interface {
	IngressPolicy(string) []rate.Budget
	LocalIngressPolicy(string) []rate.Budget
}, local bool) []rate.Budget {
	if local && s.Bridge.IsServer() {
		return policy.LocalIngressPolicy("download")
	}
	return policy.IngressPolicy("download")
}

func (s *BaseServer) DealClient(c *conn.Conn, client *file.Client, addr string,
	rb []byte, tp string, f func(), flows []*file.Flow, proxyProtocol int, localProxy bool, task *file.Tunnel) error {

	if IsIPBlacklisted(c.RemoteAddr().String(), client) {
		_ = c.Close()
		return nil
	}
	if task != nil && task.Mode == "mixProxy" && task.DestAclMode != file.AclOff {
		if !task.AllowsDestination(addr) {
			logs.Warn("mixProxy dest acl deny: client=%d task=%d dest=%s",
				client.Id, task.Id, common.ExtractHost(addr))
			_ = c.Close()
			return errors.New("destination denied by dest acl")
		}
	}
	isLocal := s.AllowLocalProxy && localProxy || client.Id < 0
	link := conn.NewLink(tp, addr, client.Cnf.Crypt, client.Cnf.Compress, c.Conn.RemoteAddr().String(), isLocal)
	link.Ingress = s.DownloadIngress(task, link.LocalProxy || client.Id < 0)
	target, err := s.Bridge.SendLinkInfo(client.Id, link, s.Task)
	if err != nil {
		logs.Warn("get connection from client Id %d  error %v", client.Id, err)
		_ = c.Close()
		return err
	}

	if f != nil {
		f()
	}
	if tp == common.CONN_TCP {
		policy := task.LocalIngressPolicy("upload")
		if !s.Bridge.IsServer() && link.Option.IngressAck {
			policy = link.Ingress
		}
		c.Conn = rate.ServerIngress.Wrap(c.Conn, policy, false, false)
	}
	isFramed := tp == common.CONN_UDP
	conn.CopyWaitGroup(target, c.Conn, link.Crypt, link.Compress, client.Rate, flows, true, proxyProtocol, rb, task, isLocal, isFramed)
	return nil
}

func IsIPBlacklisted(remote string, client *file.Client) bool {
	ip, err := netip.ParseAddr(remote)
	if err != nil {
		endpoint, err := netip.ParseAddrPort(remote)
		if err != nil {
			return false
		}
		ip = endpoint.Addr()
	}

	if global := file.GetDb().GetGlobal(); global != nil && global.BlackIpList.Contains(ip) {
		logs.Error("Global IP blacklist denied connection: ip=%s", ip)
		return true
	}
	if client != nil && client.BlackIpList.Contains(ip) {
		logs.Warn("Client IP blacklist denied connection: client=%d ip=%s", client.Id, ip)
		return true
	}
	return false
}
