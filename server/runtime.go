package server

import (
	"math"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/mcmy/nps2/bridge"
	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/lib/version"
	"github.com/mcmy/nps2/server/connection"
	"github.com/mcmy/nps2/server/tool"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	psnet "github.com/shirou/gopsutil/v4/net"
)

var (
	// Cache
	cacheMu         sync.RWMutex
	dashboardCache  map[string]interface{}
	lastRefresh     time.Time
	lastFullRefresh time.Time

	// Net IO
	samplerOnce    sync.Once
	lastBytesSent  uint64
	lastBytesRecv  uint64
	lastSampleTime time.Time
	ioSendRate     atomic.Value // float64
	ioRecvRate     atomic.Value // float64
)

func startSpeedSampler() {
	samplerOnce.Do(func() {
		if io1, _ := psnet.IOCounters(false); len(io1) > 0 {
			lastBytesSent = io1[0].BytesSent
			lastBytesRecv = io1[0].BytesRecv
		}
		lastSampleTime = time.Now()

		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for now := range ticker.C {
				if io2, _ := psnet.IOCounters(false); len(io2) > 0 {
					sent := io2[0].BytesSent
					recv := io2[0].BytesRecv
					elapsed := now.Sub(lastSampleTime).Seconds()

					// calculate bytes/sec
					rateSent := float64(sent-lastBytesSent) / elapsed
					rateRecv := float64(recv-lastBytesRecv) / elapsed

					ioSendRate.Store(rateSent)
					ioRecvRate.Store(rateRecv)

					lastBytesSent = sent
					lastBytesRecv = recv
					lastSampleTime = now
				}
			}
		}()
	})
}

func InitDashboardData() {
	startSpeedSampler()
	GetDashboardData(true)
	//return
}

func GetDashboardData(force bool) map[string]interface{} {
	cacheMu.RLock()
	cached := dashboardCache
	lastR := lastRefresh
	lastFR := lastFullRefresh
	cacheMu.RUnlock()

	if cached != nil && !force && time.Since(lastFR) < 5*time.Second {
		if time.Since(lastR) < 1*time.Second {
			return cached
		}

		tcpCount := 0
		file.GetDb().JsonDb.Clients.Range(func(key, value interface{}) bool {
			tcpCount += int(value.(*file.Client).NowConn)
			return true
		})

		var cpuVal interface{}
		if cpuPercent, err := cpu.Percent(0, true); err == nil {
			var sum float64
			for _, v := range cpuPercent {
				sum += v
			}
			if n := len(cpuPercent); n > 0 {
				cpuVal = math.Round(sum / float64(n))
			}
		}

		var loadVal interface{}
		if loads, err := load.Avg(); err == nil {
			loadVal = loads.String()
		}

		var swapVal interface{}
		if swap, err := mem.SwapMemory(); err == nil {
			swapVal = math.Round(swap.UsedPercent)
		}

		var virtVal interface{}
		if vir, err := mem.VirtualMemory(); err == nil {
			virtVal = math.Round(vir.UsedPercent)
		}

		protoVals := map[string]int64{}
		if pcounters, err := psnet.ProtoCounters(nil); err == nil {
			for _, v := range pcounters {
				if val, ok := v.Stats["CurrEstab"]; ok {
					protoVals[v.Protocol] = val
				}
			}
		}
		if _, ok := protoVals["tcp"]; !ok {
			if conns, err := psnet.Connections("tcp"); err == nil {
				protoVals["tcp"] = int64(len(conns))
			}
		}
		if _, ok := protoVals["udp"]; !ok {
			if conns, err := psnet.Connections("udp"); err == nil {
				protoVals["udp"] = int64(len(conns))
			}
		}

		var ioSend, ioRecv interface{}
		if v, ok := ioSendRate.Load().(float64); ok {
			ioSend = v
		}
		if v, ok := ioRecvRate.Load().(float64); ok {
			ioRecv = v
		}

		upTime := common.GetRunTime()

		now := time.Now()

		cacheMu.Lock()
		dst := dashboardCache
		if dst == nil {
			dst = cached
		}
		dst["upTime"] = upTime
		dst["tcpCount"] = tcpCount
		if cpuVal != nil {
			dst["cpu"] = cpuVal
		}
		if loadVal != nil {
			dst["load"] = loadVal
		}
		if swapVal != nil {
			dst["swap_mem"] = swapVal
		}
		if virtVal != nil {
			dst["virtual_mem"] = virtVal
		}
		for k, v := range protoVals {
			dst[k] = v
		}
		if ioSend != nil {
			dst["io_send"] = ioSend
		}
		if ioRecv != nil {
			dst["io_recv"] = ioRecv
		}
		lastRefresh = now
		cacheMu.Unlock()

		return dst
	}

	data := make(map[string]interface{})
	data["version"] = version.VERSION
	data["minVersion"] = GetMinVersion()
	data["hostCount"] = common.GetSyncMapLen(&file.GetDb().JsonDb.Hosts)
	data["clientCount"] = common.GetSyncMapLen(&file.GetDb().JsonDb.Clients)
	if beego.AppConfig.DefaultString("public_vkey", "") != "" { // remove public vkey
		data["clientCount"] = data["clientCount"].(int) - 1
	}

	accounted := dealClientData()

	c := 0
	var in, out int64
	file.GetDb().JsonDb.Clients.Range(func(key, value interface{}) bool {
		v := value.(*file.Client)
		if v.IsConnect {
			c++
		}
		known := accounted[v.Id]
		v.Flow.RLock()
		clientIn := v.Flow.InletFlow - known.in
		clientOut := v.Flow.ExportFlow - known.out
		v.Flow.RUnlock()
		if clientIn < 0 {
			clientIn = 0
		}
		if clientOut < 0 {
			clientOut = 0
		}
		in += v.InletFlow + clientIn/2
		out += v.ExportFlow + clientOut/2
		return true
	})
	data["clientOnlineCount"] = c
	data["inletFlowCount"] = int(in)
	data["exportFlowCount"] = int(out)

	var tcpN, udpN, secretN, socks5N, p2pN, httpN, clientLinkN int
	file.GetDb().JsonDb.Tasks.Range(func(key, value interface{}) bool {
		t := value.(*file.Tunnel)
		switch t.Mode {
		case file.ModeClientLink:
			clientLinkN++
		case "tcp":
			tcpN++
		case "socks5":
			socks5N++
		case "httpProxy":
			httpN++
		case "mixProxy":
			if t.HttpProxy {
				httpN++
			}
			if t.Socks5Proxy {
				socks5N++
			}
		case "udp":
			udpN++
		case "p2p":
			p2pN++
		case "secret":
			secretN++
		}
		return true
	})
	data["clientLinkCount"] = clientLinkN
	data["tcpC"] = tcpN
	data["udpCount"] = udpN
	data["socks5Count"] = socks5N
	data["httpProxyCount"] = httpN
	data["secretCount"] = secretN
	data["p2pCount"] = p2pN

	bridgeType := beego.AppConfig.DefaultString("bridge_type", "")
	if bridgeType == "both" {
		bridgeType = "tcp"
	}
	data["bridgeType"] = bridgeType
	data["httpProxyPort"] = beego.AppConfig.DefaultString("http_proxy_port", "")
	data["httpsProxyPort"] = beego.AppConfig.DefaultString("https_proxy_port", "")
	data["ipLimit"] = beego.AppConfig.DefaultString("ip_limit", "")
	data["flowStoreInterval"] = beego.AppConfig.DefaultString("flow_store_interval", "")
	data["serverIp"] = common.GetServerIp(connection.P2pIp)
	data["serverIpv4"] = common.GetOutboundIPv4().String()
	data["serverIpv6"] = common.GetOutboundIPv6().String()
	data["p2pIp"] = connection.P2pIp
	data["p2pPort"] = connection.P2pPort
	data["p2pAddr"] = common.BuildAddress(common.GetServerIp(connection.P2pIp), strconv.Itoa(connection.P2pPort))
	data["logLevel"] = beego.AppConfig.DefaultString("log_level", "")
	data["upTime"] = common.GetRunTime()
	data["upSecs"] = common.GetRunSecs()
	data["startTime"] = common.GetStartTime()

	tcpCount := 0
	file.GetDb().JsonDb.Clients.Range(func(key, value interface{}) bool {
		tcpCount += int(value.(*file.Client).NowConn)
		return true
	})
	data["tcpCount"] = tcpCount

	if cpuPercent, err := cpu.Percent(0, true); err == nil {
		var cpuAll float64
		for _, v := range cpuPercent {
			cpuAll += v
		}
		if n := len(cpuPercent); n > 0 {
			data["cpu"] = math.Round(cpuAll / float64(n))
		}
	}
	if loads, err := load.Avg(); err == nil {
		data["load"] = loads.String()
	}
	if swap, err := mem.SwapMemory(); err == nil {
		data["swap_mem"] = math.Round(swap.UsedPercent)
	}
	if vir, err := mem.VirtualMemory(); err == nil {
		data["virtual_mem"] = math.Round(vir.UsedPercent)
	}
	if pcounters, err := psnet.ProtoCounters(nil); err == nil {
		for _, v := range pcounters {
			if val, ok := v.Stats["CurrEstab"]; ok {
				data[v.Protocol] = val
			}
		}
	}
	if _, ok := data["tcp"]; !ok {
		if conns, err := psnet.Connections("tcp"); err == nil {
			data["tcp"] = int64(len(conns))
		}
	}
	if _, ok := data["udp"]; !ok {
		if conns, err := psnet.Connections("udp"); err == nil {
			data["udp"] = int64(len(conns))
		}
	}

	if v, ok := ioSendRate.Load().(float64); ok {
		data["io_send"] = v
	}
	if v, ok := ioRecvRate.Load().(float64); ok {
		data["io_recv"] = v
	}

	serverHost := common.GetServerIp(connection.P2pIp)
	bridgeHost := common.GetIpByAddr(beego.AppConfig.DefaultString("bridge_addr", serverHost))
	if bridgeHost == "" {
		bridgeHost = serverHost
	}
	buildEndpoint := func(enabled bool, bridgeType, host string, port int, path string, alpn string) map[string]interface{} {
		active := enabled && port > 0 && host != ""
		addr := ""
		if active {
			addr = net.JoinHostPort(host, strconv.Itoa(port))
			if path != "" {
				addr += path
			}
			if alpn != "" && alpn != "nps" {
				addr += "/" + alpn
			}
		}
		return map[string]interface{}{
			"enabled": active,
			"type":    bridgeType,
			"ip":      host,
			"port":    port,
			"addr":    addr,
			"path":    path,
			"alpn":    alpn,
		}
	}
	primaryType := beego.AppConfig.DefaultString("bridge_type", "")
	if primaryType == "both" {
		primaryType = "tcp"
	}
	primary := buildEndpoint(false, primaryType, bridgeHost, connection.BridgePort, "", "")
	switch {
	case beego.AppConfig.DefaultBool("bridge_tls_show", bridge.ServerTlsEnable):
		primaryType = "tls"
		primary = buildEndpoint(true, primaryType,
			beego.AppConfig.DefaultString("bridge_tls_show_ip", bridgeHost),
			connection.BridgeTlsPort,
			"",
			"",
		)
	case beego.AppConfig.DefaultBool("bridge_quic_show", bridge.ServerQuicEnable):
		primaryType = "quic"
		primary = buildEndpoint(true, primaryType,
			beego.AppConfig.DefaultString("bridge_quic_show_ip", bridgeHost),
			connection.BridgeQuicPort,
			"",
			beego.AppConfig.DefaultString("bridge_quic_show_alpn", connection.QuicAlpn[0]),
		)
	case beego.AppConfig.DefaultBool("bridge_wss_show", bridge.ServerWssEnable):
		primaryType = "wss"
		primary = buildEndpoint(true, primaryType,
			beego.AppConfig.DefaultString("bridge_wss_show_ip", bridgeHost),
			connection.BridgeWssPort,
			beego.AppConfig.DefaultString("bridge_show_path", connection.BridgePath),
			"",
		)
	case beego.AppConfig.DefaultBool("bridge_tcp_show", bridge.ServerTcpEnable):
		primaryType = "tcp"
		primary = buildEndpoint(true, primaryType,
			beego.AppConfig.DefaultString("bridge_tcp_show_ip", bridgeHost),
			connection.BridgeTcpPort,
			"",
			"",
		)
	case beego.AppConfig.DefaultBool("bridge_kcp_show", bridge.ServerKcpEnable):
		primaryType = "kcp"
		primary = buildEndpoint(true, primaryType,
			beego.AppConfig.DefaultString("bridge_kcp_show_ip", bridgeHost),
			connection.BridgeKcpPort,
			"",
			"",
		)
	case beego.AppConfig.DefaultBool("bridge_ws_show", bridge.ServerWsEnable):
		primaryType = "ws"
		primary = buildEndpoint(true, primaryType,
			beego.AppConfig.DefaultString("bridge_ws_show_ip", bridgeHost),
			connection.BridgeWsPort,
			beego.AppConfig.DefaultString("bridge_show_path", connection.BridgePath),
			"",
		)
	}
	data["display"] = map[string]interface{}{
		"bridge": map[string]interface{}{
			"primary": primary,
			"tcp": buildEndpoint(beego.AppConfig.DefaultBool("bridge_tcp_show", bridge.ServerTcpEnable), "tcp",
				beego.AppConfig.DefaultString("bridge_tcp_show_ip", bridgeHost), connection.BridgeTcpPort, "", ""),
			"kcp": buildEndpoint(beego.AppConfig.DefaultBool("bridge_kcp_show", bridge.ServerKcpEnable), "kcp",
				beego.AppConfig.DefaultString("bridge_kcp_show_ip", bridgeHost), connection.BridgeKcpPort, "", ""),
			"tls": buildEndpoint(beego.AppConfig.DefaultBool("bridge_tls_show", bridge.ServerTlsEnable), "tls",
				beego.AppConfig.DefaultString("bridge_tls_show_ip", bridgeHost), connection.BridgeTlsPort, "", ""),
			"quic": buildEndpoint(beego.AppConfig.DefaultBool("bridge_quic_show", bridge.ServerQuicEnable), "quic",
				beego.AppConfig.DefaultString("bridge_quic_show_ip", bridgeHost), connection.BridgeQuicPort, "",
				beego.AppConfig.DefaultString("bridge_quic_show_alpn", connection.QuicAlpn[0])),
			"ws": buildEndpoint(beego.AppConfig.DefaultBool("bridge_ws_show", bridge.ServerWsEnable), "ws",
				beego.AppConfig.DefaultString("bridge_ws_show_ip", bridgeHost), connection.BridgeWsPort,
				beego.AppConfig.DefaultString("bridge_show_path", connection.BridgePath), ""),
			"wss": buildEndpoint(beego.AppConfig.DefaultBool("bridge_wss_show", bridge.ServerWssEnable), "wss",
				beego.AppConfig.DefaultString("bridge_wss_show_ip", bridgeHost), connection.BridgeWssPort,
				beego.AppConfig.DefaultString("bridge_show_path", connection.BridgePath), ""),
		},
		"http_proxy_port":  beego.AppConfig.DefaultString("http_proxy_port", ""),
		"https_proxy_port": beego.AppConfig.DefaultString("https_proxy_port", ""),
	}

	// chart
	deciles := tool.ChartDeciles()
	for i, v := range deciles {
		data["sys"+strconv.Itoa(i+1)] = v
	}

	now := time.Now()
	cacheMu.Lock()
	dashboardCache = data
	lastRefresh = now
	lastFullRefresh = now
	cacheMu.Unlock()

	return data
}

func GetVersion() string {
	return version.VERSION
}

func GetMinVersion() string {
	return version.GetMinVersion(bridge.ServerSecureMode)
}

func GetCurrentYear() int {
	return time.Now().Year()
}
