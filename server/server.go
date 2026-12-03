package server

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/mcmy/nps2/bridge"
	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/lib/index"
	"github.com/mcmy/nps2/lib/logs"
	"github.com/mcmy/nps2/lib/rate"
	"github.com/mcmy/nps2/lib/version"
	"github.com/mcmy/nps2/server/connection"
	"github.com/mcmy/nps2/server/proxy"
	"github.com/mcmy/nps2/server/proxy/httpproxy"
	"github.com/mcmy/nps2/server/tool"
)

var (
	Bridge          *bridge.Bridge
	RunList         sync.Map //map[int]interface{}
	once            sync.Once
	HttpProxyCache  = index.NewAnyIntIndex()
	taskLifecycleMu sync.Mutex
	// Guarded by taskLifecycleMu. An edit releases the global lock during NPC I/O.
	clientLinkEdits = make(map[int]chan struct{})
)

const pingTimeout = 15 * time.Second

func init() {
	RunList = sync.Map{}
	tool.SetLookup(func(id int) (tool.Dialer, bool) {
		if v, ok := RunList.Load(id); ok {
			if svr, ok := v.(*proxy.TunnelModeServer); ok {
				if !strings.Contains(svr.Task.Target.TargetStr, "tunnel://") {
					return svr, true
				}
			}
		}
		return nil, false
	})
}

// InitFromDb init task from db
func InitFromDb() {
	if allowLocalProxy, _ := beego.AppConfig.Bool("allow_local_proxy"); allowLocalProxy {
		db := file.GetDb()
		if _, err := db.GetClient(-1); err != nil {
			local := new(file.Client)
			local.Id = -1
			local.Remark = "Local Proxy"
			local.Addr = "127.0.0.1"
			local.Cnf = new(file.Config)
			local.Flow = new(file.Flow)
			local.Rate = rate.NewRate(0)
			local.Rate.Start()
			local.NowConn = 0
			local.Status = true
			local.ConfigConnAllow = true
			local.Version = version.VERSION
			local.VerifyKey = "localproxy"
			db.JsonDb.Clients.Store(local.Id, local)
			logs.Info("Auto create local proxy client.")
		}
	}

	//Add a public password
	if vkey := beego.AppConfig.DefaultString("public_vkey", ""); vkey != "" {
		c := file.NewClient(vkey, true, true)
		_ = file.GetDb().NewClient(c)
		RunList.Store(c.Id, nil)
		//RunList[c.Id] = nil
	}
	//Initialize services in server-side files
	file.GetDb().JsonDb.Tasks.Range(func(key, value interface{}) bool {
		if value.(*file.Tunnel).Status {
			_ = AddTask(value.(*file.Tunnel))
		}
		return true
	})
}

// DealBridgeTask get bridge command
func DealBridgeTask() {
	for {
		select {
		case h := <-Bridge.OpenHost:
			if h != nil {
				HttpProxyCache.Remove(h.Id)
			}
		case t := <-Bridge.OpenTask:
			if t != nil {
				//_ = AddTask(t)
				_ = StopServer(t.Id)
				if err := StartTask(t.Id); err != nil {
					logs.Error("StartTask(%d) error: %v", t.Id, err)
				}
			}
		case t := <-Bridge.CloseTask:
			if t != nil {
				_ = StopServer(t.Id)
			}
		case id := <-Bridge.CloseClient:
			DelTunnelAndHostByClientId(id, true)
			if v, ok := file.GetDb().JsonDb.Clients.Load(id); ok {
				if v.(*file.Client).NoStore {
					_ = file.GetDb().DelClient(id)
				}
			}
		//case tunnel := <-Bridge.OpenTask:
		//	_ = StartTask(tunnel.Id)
		case s := <-Bridge.SecretChan:
			if s != nil {
				logs.Trace("New secret connection, addr %v", s.Conn.Conn.RemoteAddr())
				if t := file.GetDb().GetTaskByMd5Password(s.Password); t != nil {
					if t.Status {
						allowLocalProxy := beego.AppConfig.DefaultBool("allow_local_proxy", false)
						allowSecretLink := beego.AppConfig.DefaultBool("allow_secret_link", false)
						allowSecretLocal := beego.AppConfig.DefaultBool("allow_secret_local", false)
						go func() {
							_ = proxy.NewSecretServer(Bridge, t, allowLocalProxy, allowSecretLink, allowSecretLocal).HandleSecret(s.Conn)
						}()
					} else {
						_ = s.Conn.Close()
						logs.Trace("This key %s cannot be processed,status is close", s.Password)
					}
				} else {
					logs.Trace("This key %s cannot be processed", s.Password)
					_ = s.Conn.Close()
				}
			}
		}
	}
}

// StartNPS prepares the NPS management service and returns it to the service manager.
func StartNPS(bridgeDisconnect int) (*WebServer, error) {
	web, err := prepareNPS(bridgeDisconnect)
	if err != nil {
		return nil, err
	}
	go func() {
		if err := web.Serve(); err != nil {
			logs.Error("web listener failed: %v", err)
			os.Exit(1)
		}
	}()
	return web, nil
}

// StartNewServer starts the requested service and runs it until it stops.
func StartNewServer(cnf *file.Tunnel, bridgeDisconnect int) {
	if cnf.Mode == "webServer" {
		web, err := prepareNPS(bridgeDisconnect)
		if err != nil {
			logs.Error("%v", err)
			return
		}
		if err := web.Serve(); err != nil {
			logs.Error("%v", err)
		}
		return
	}

	initBridge(bridgeDisconnect)
	if err := startBridge(); err != nil {
		logs.Error("%v", err)
		return
	}
	svr := NewMode(Bridge, cnf)
	if svr == nil {
		logs.Error("Incorrect startup mode %s", cnf.Mode)
		return
	}
	if err := svr.Start(); err != nil {
		logs.Error("%v", err)
		return
	}
	RunList.Store(cnf.Id, svr)
}

func prepareNPS(bridgeDisconnect int) (*WebServer, error) {
	initBridge(bridgeDisconnect)
	web := NewWebServer(Bridge)
	if err := web.Prepare(); err != nil {
		return nil, err
	}

	if err := startBridge(); err != nil {
		_ = web.Close()
		return nil, err
	}
	InitFromDb()
	if err := AddTask(&file.Tunnel{Mode: "httpHostServer", Status: true}); err != nil {
		_ = web.Close()
		return nil, err
	}
	return web, nil
}

func initBridge(bridgeDisconnect int) {
	Bridge = bridge.NewTunnel(common.GetBoolByStr(beego.AppConfig.DefaultString("ip_limit", "")), &RunList, bridgeDisconnect)
}

func startBridge() error {
	if err := Bridge.StartTunnel(); err != nil {
		return fmt.Errorf("start server bridge: %w", err)
	}
	if p, err := beego.AppConfig.Int("p2p_port"); err == nil {
		for i := 0; i < 3; i++ {
			port := p + i
			if common.TestUdpPort(port) {
				go func(pp int) { _ = proxy.NewP2PServer(pp).Start() }(port)
				logs.Info("Started P2P Server on port %d", port)
			} else {
				logs.Error("Port %d is unavailable.", port)
			}
		}
	}
	go DealBridgeTask()
	go dealClientFlow()
	InitDashboardData()
	return nil
}

func dealClientFlow() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		dealClientData()
	}
}

func PingClient(id int, addr string) int {
	if id <= 0 {
		return 0
	}
	link := conn.NewLink("ping", "", false, false, addr, false)
	link.Option.NeedAck = true
	link.Option.Timeout = pingTimeout
	start := time.Now()
	target, err := Bridge.SendLinkInfo(id, link, nil)
	if err != nil {
		logs.Warn("get connection from client Id %d error %v", id, err)
		return -1
	}
	rtt := int(time.Since(start).Milliseconds())
	_ = target.Close()
	return rtt
}

// NewMode new a server by mode name
func NewMode(Bridge *bridge.Bridge, c *file.Tunnel) proxy.Service {
	var service proxy.Service
	allowLocalProxy := beego.AppConfig.DefaultBool("allow_local_proxy", false)
	if c.Ports != "" && (c.Mode == "tcp" || c.Mode == "udp") {
		if c.Target == nil {
			logs.Error("taskId %d invalid port range: target is empty", c.Id)
			return nil
		}
		mappings, err := common.ParseTunnelPortMappings(c.Ports, c.Target.TargetStr)
		if err != nil {
			logs.Error("taskId %d invalid port range: %v", c.Id, err)
			return nil
		}
		return proxy.NewPortRangeService(Bridge, c, mappings, allowLocalProxy)
	}
	switch c.Mode {
	case "tcp", "file":
		service = proxy.NewTunnelModeServer(proxy.ProcessTunnel, Bridge, c, allowLocalProxy)
	case "mixProxy", "socks5", "httpProxy":
		service = proxy.NewTunnelModeServer(proxy.ProcessMix, Bridge, c, allowLocalProxy)
		//service = proxy.NewSock5ModeServer(Bridge, c)
		//service = proxy.NewTunnelModeServer(proxy.ProcessHttp, Bridge, c)
	case "tcpTrans":
		service = proxy.NewTunnelModeServer(proxy.HandleTrans, Bridge, c, allowLocalProxy)
	case "udp":
		service = proxy.NewUdpModeServer(Bridge, c, allowLocalProxy)
	case file.ModeClientLink:
		if Bridge != nil {
			service = proxy.NewClientLinkServer(Bridge, c)
		}
	case "webServer":
		service = NewWebServer(Bridge)
	case "httpHostServer":
		httpPort := connection.HttpPort
		httpsPort := connection.HttpsPort
		http3Port := connection.Http3Port
		//useCache, _ := beego.AppConfig.Bool("http_cache")
		//cacheLen, _ := beego.AppConfig.Int("http_cache_length")
		addOrigin, _ := beego.AppConfig.Bool("http_add_origin_header")
		httpOnlyPass := beego.AppConfig.DefaultString("x_nps_http_only", "")
		service = httpproxy.NewHttpProxy(Bridge, c, httpPort, httpsPort, http3Port, httpOnlyPass, addOrigin, allowLocalProxy, HttpProxyCache)
	}
	return service
}

// StopServer stop server
func StopServer(id int) error {
	lockTaskLifecycle(id)
	defer taskLifecycleMu.Unlock()
	return stopServerLocked(id)
}

func stopServerLocked(id int) error {
	t, err := file.GetDb().GetTask(id)
	if err != nil {
		return err
	}
	if t.Mode == file.ModeClientLink {
		// Persist final counters after the remote listener and its streams close.
		defer func() {
			t.Status = false
			_ = file.GetDb().UpdateTask(t)
		}()
	} else {
		t.Status = false
		_ = file.GetDb().UpdateTask(t)
	}
	logs.Info("close port %d,remark %s,client id %d,task id %d", t.Port, t.Remark, t.Client.Id, t.Id)
	//if v, ok := RunList[id]; ok {
	if v, ok := RunList.Load(id); ok {
		if svr, ok := v.(proxy.Service); ok {
			if err := svr.Close(); err != nil {
				return err
			}
			logs.Info("stop server id %d", id)
		} else {
			logs.Warn("stop server id %d error", id)
		}
		//delete(RunList, id)
		RunList.Delete(id)
		return nil
	}
	return errors.New("task is not running")
}

// AddTask add task
func AddTask(t *file.Tunnel) error {
	lockTaskLifecycle(t.Id)
	defer taskLifecycleMu.Unlock()
	return addTaskLocked(t)
}

func addTaskLocked(t *file.Tunnel) error {
	if t.Mode == "secret" || t.Mode == "p2p" {
		logs.Info("secret task %s start ", t.Remark)
		//RunList[t.Id] = nil
		RunList.Store(t.Id, nil)
		return nil
	}
	if t.Mode == file.ModeClientLink {
		if existing, _ := RunList.Load(t.Id); existing != nil {
			return nil
		}
	}
	ports, err := tunnelServerPorts(t)
	if err != nil {
		return err
	}
	for _, port := range ports {
		if !tool.IsServerPortAllowed(port, t.Mode) && t.Mode != "httpHostServer" {
			logs.Error("taskId %d start error port %d open failed", t.Id, port)
			return fmt.Errorf("port %d is outside the allowed range", port)
		}
	}
	if svr := NewMode(Bridge, t); svr != nil {
		if prepared, ok := svr.(proxy.PreparedService); ok {
			if err := prepared.Prepare(); err != nil {
				_ = prepared.Close()
				return fmt.Errorf("listen on ports %s: %w", tunnelPortLabel(t), err)
			}
		} else {
			for _, port := range ports {
				if !tool.TestServerPort(port, t.Mode) && t.Mode != "httpHostServer" {
					return fmt.Errorf("port %d open error", port)
				}
			}
		}
		if minute, err := beego.AppConfig.Int("flow_store_interval"); err == nil && minute > 0 {
			go flowSession(time.Minute * time.Duration(minute))
		}
		logs.Info("tunnel task %s start mode：%s ports %s", t.Remark, t.Mode, tunnelPortLabel(t))
		//RunList[t.Id] = svr
		RunList.Store(t.Id, svr)
		go func() {
			var err error
			if prepared, ok := svr.(proxy.PreparedService); ok {
				err = prepared.Serve()
			} else {
				err = svr.Start()
			}
			if err != nil && !errors.Is(err, net.ErrClosed) {
				logs.Error("clientId %d taskId %d start error %v", t.Client.Id, t.Id, err)
			}
			RunList.CompareAndDelete(t.Id, svr)
		}()
	} else {
		return errors.New("the mode is not correct")
	}
	return nil
}

// StartTask start task
func StartTask(id int) error {
	lockTaskLifecycle(id)
	defer taskLifecycleMu.Unlock()
	if t, err := file.GetDb().GetTask(id); err != nil {
		return err
	} else {
		err = addTaskLocked(t)
		if err != nil {
			return err
		}
		t.Status = true
		_ = file.GetDb().UpdateTask(t)
	}
	return nil
}

// ReplaceTask swaps a persisted task and its runtime as one lifecycle
// operation. If the new listener cannot start, the previous configuration is
// restored and restarted when it was enabled.
func ReplaceTask(id int, next *file.Tunnel, resetFlow ...bool) error {
	lockTaskLifecycle(id)
	defer taskLifecycleMu.Unlock()

	persisted, err := file.GetDb().GetTask(id)
	if err != nil {
		return err
	}
	clientLink := persisted.Mode == file.ModeClientLink || next.Mode == file.ModeClientLink
	if next.Mode == file.ModeClientLink {
		if err := next.ValidateClientLink(); err != nil {
			return err
		}
		if _, _, err := file.GetDb().GetClientLinkClients(next); err != nil {
			return err
		}
	}
	shouldRun := persisted.Status
	if shouldRun && next.Mode == file.ModeClientLink {
		if Bridge == nil {
			return errors.New("客户端互联服务尚未启动")
		}
		if current, ok := RunList.Load(id); ok {
			if service, ok := current.(proxy.Service); ok {
				return replaceEnabledClientLink(Bridge, persisted, next, service, len(resetFlow) > 0 && resetFlow[0])
			}
		}
	}

	if current, ok := RunList.Load(id); ok {
		if service, ok := current.(proxy.Service); ok {
			if err := service.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				return fmt.Errorf("stop previous task: %w", err)
			}
		}
		RunList.CompareAndDelete(id, current)
	}
	previous := persisted.Clone()
	if clientLink {
		next.NowConn = 0
		if (len(resetFlow) == 0 || !resetFlow[0]) && previous.Flow != nil && next.Flow != nil {
			next.Flow.InletFlow = previous.Flow.InletFlow
			next.Flow.ExportFlow = previous.Flow.ExportFlow
		}
	}

	next.Status = false
	if err := file.GetDb().UpdateTask(next); err != nil {
		return err
	}
	if !shouldRun {
		return nil
	}
	if err := addTaskLocked(next); err == nil {
		next.Status = true
		return file.GetDb().UpdateTask(next)
	} else {
		startErr := err
		previous.Status = false
		if rollbackErr := file.GetDb().UpdateTask(previous); rollbackErr != nil {
			return fmt.Errorf("start updated task: %v; restore configuration: %w", startErr, rollbackErr)
		}
		if rollbackErr := addTaskLocked(previous); rollbackErr != nil {
			return fmt.Errorf("start updated task: %v; restart previous task: %w", startErr, rollbackErr)
		}
		previous.Status = true
		if rollbackErr := file.GetDb().UpdateTask(previous); rollbackErr != nil {
			return fmt.Errorf("start updated task: %v; persist restored task: %w", startErr, rollbackErr)
		}
		return fmt.Errorf("start updated task: %w; previous configuration restored", startErr)
	}
}

func tunnelServerPorts(t *file.Tunnel) ([]int, error) {
	if t.Mode == file.ModeClientLink {
		return nil, nil
	}
	if t.Ports == "" || (t.Mode != "tcp" && t.Mode != "udp") {
		return []int{t.Port}, nil
	}
	if t.Target == nil {
		return nil, errors.New("range mapping target is empty")
	}
	mappings, err := common.ParseTunnelPortMappings(t.Ports, t.Target.TargetStr)
	if err != nil {
		return nil, err
	}
	ports := make([]int, len(mappings))
	for i, mapping := range mappings {
		ports[i] = mapping.ServerPort
	}
	return ports, nil
}

func tunnelPortLabel(t *file.Tunnel) string {
	if t.Ports != "" {
		return t.Ports
	}
	return fmt.Sprintf("%d", t.Port)
}

// DelTask delete task
func DelTask(id int) error {
	lockTaskLifecycle(id)
	defer taskLifecycleMu.Unlock()
	return delTaskLocked(id)
}

func delTaskLocked(id int) error {
	//if _, ok := RunList[id]; ok {
	if _, ok := RunList.Load(id); ok {
		if err := stopServerLocked(id); err != nil {
			return err
		}
	}
	return file.GetDb().DelTask(id)
}

// DelTunnelAndHostByClientId delete all host and tasks by client id
func DelTunnelAndHostByClientId(clientId int, justDelNoStore bool) {
	taskLifecycleMu.Lock()
	defer taskLifecycleMu.Unlock()
	delTunnelAndHostByClientIDLocked(clientId, justDelNoStore)
}

func delTunnelAndHostByClientIDLocked(clientId int, justDelNoStore bool) {
	var ids []int
	file.GetDb().JsonDb.Tasks.Range(func(key, value interface{}) bool {
		v := value.(*file.Tunnel)
		if justDelNoStore && !v.NoStore {
			return true
		}
		if v.Client.Id == clientId || (!justDelNoStore && v.Mode == file.ModeClientLink && v.TargetClientId == clientId) {
			ids = append(ids, v.Id)
		}
		return true
	})
	for _, id := range ids {
		waitTaskEditLocked(id)
		t, err := file.GetDb().GetTask(id)
		if err != nil || (justDelNoStore && !t.NoStore) {
			continue
		}
		if t.Client.Id != clientId && (justDelNoStore || t.Mode != file.ModeClientLink || t.TargetClientId != clientId) {
			continue
		}
		_ = delTaskLocked(id)
	}
	ids = ids[:0]
	file.GetDb().JsonDb.Hosts.Range(func(key, value interface{}) bool {
		v := value.(*file.Host)
		if justDelNoStore && !v.NoStore {
			return true
		}
		if v.Client.Id == clientId {
			ids = append(ids, v.Id)
		}
		return true
	})
	for _, id := range ids {
		HttpProxyCache.Remove(id)
		_ = file.GetDb().DelHost(id)
	}
}

// DeleteClient removes a client and its tasks under the task lifecycle lock.
func DeleteClient(clientId int) error {
	taskLifecycleMu.Lock()
	defer taskLifecycleMu.Unlock()
	if err := file.GetDb().DelClient(clientId); err != nil {
		return err
	}
	delTunnelAndHostByClientIDLocked(clientId, false)
	DelClientConnect(clientId)
	return nil
}

// DelClientConnect close the client
func DelClientConnect(clientId int) {
	if Bridge != nil {
		Bridge.DelClient(clientId)
	}
}

type endpointTraffic struct{ in, out int64 }

func dealClientData() map[int]endpointTraffic {
	// The dashboard includes each task once. Track the amounts already recorded
	// in endpoint counters before adding residual traffic from deleted tasks.
	accounted := make(map[int]endpointTraffic)
	account := func(id int, in, out int64) {
		total := accounted[id]
		accounted[id] = endpointTraffic{total.in + in, total.out + out}
	}
	//logs.Info("dealClientData.........")
	file.GetDb().JsonDb.Clients.Range(func(key, value interface{}) bool {
		v := value.(*file.Client)
		if vv, ok := Bridge.Client.Load(v.Id); ok {
			v.IsConnect = true
			v.LastOnlineTime = time.Now().Format("2006-01-02 15:04:05")
			cli := vv.(*bridge.Client)
			node, ok := cli.GetNodeByUUID(cli.LastUUID)
			var ver string
			if ok {
				ver = node.Version
			}
			count := cli.NodeCount()
			if count > 1 {
				ver = fmt.Sprintf("%s(%d)", ver, cli.NodeCount())
			}
			v.Version = ver
		} else if v.Id <= 0 {
			if allowLocalProxy, _ := beego.AppConfig.Bool("allow_local_proxy"); allowLocalProxy {
				v.IsConnect = v.Status
				v.Version = version.VERSION
				v.Mode = "local"
				v.LocalAddr = common.GetOutboundIP().String()
				// Add Local Client
				if _, exists := Bridge.Client.Load(v.Id); !exists && v.Status {
					Bridge.Client.Store(v.Id, bridge.NewClient(v.Id, bridge.NewNode("127.0.0.1", version.VERSION, version.GetLatestIndex())))
					logs.Debug("Inserted virtual client for ID %d", v.Id)
				}
			} else {
				v.IsConnect = false
			}
		} else {
			v.IsConnect = false
		}
		v.InletFlow = 0
		v.ExportFlow = 0
		return true
	})
	file.GetDb().JsonDb.Hosts.Range(func(key, value interface{}) bool {
		h := value.(*file.Host)
		c, err := file.GetDb().GetClient(h.Client.Id)
		if err != nil {
			return true
		}
		h.Flow.RLock()
		in, out := h.Flow.InletFlow, h.Flow.ExportFlow
		h.Flow.RUnlock()
		c.InletFlow += in
		c.ExportFlow += out
		account(c.Id, in+out, in+out)
		return true
	})
	file.GetDb().JsonDb.Tasks.Range(func(key, value interface{}) bool {
		t := value.(*file.Tunnel)
		c, err := file.GetDb().GetClient(t.Client.Id)
		if err != nil {
			return true
		}
		t.Flow.RLock()
		in, out := t.Flow.InletFlow, t.Flow.ExportFlow
		t.Flow.RUnlock()
		c.InletFlow += in
		c.ExportFlow += out
		if t.Mode == file.ModeClientLink {
			account(c.Id, out, in)
			account(t.TargetClientId, in, out)
		} else {
			account(c.Id, in+out, in+out)
		}
		return true
	})
	return accounted
}

func flowSession(m time.Duration) {
	file.GetDb().JsonDb.StoreHostToJsonFile()
	file.GetDb().JsonDb.StoreTasksToJsonFile()
	file.GetDb().JsonDb.StoreClientsToJsonFile()
	file.GetDb().JsonDb.StoreGlobalToJsonFile()
	once.Do(func() {
		go func() {
			ticker := time.NewTicker(m)
			defer ticker.Stop()
			for range ticker.C {
				file.GetDb().JsonDb.StoreHostToJsonFile()
				file.GetDb().JsonDb.StoreTasksToJsonFile()
				file.GetDb().JsonDb.StoreClientsToJsonFile()
				file.GetDb().JsonDb.StoreGlobalToJsonFile()
			}
		}()
	})
}
