package controllers

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/server"
	"github.com/mcmy/nps2/server/tool"
)

func (s *IndexController) GetTunnel() {
	start, length := s.GetAjaxParams()
	taskType := s.getEscapeString("type")
	clientId := s.GetIntNoErr("client_id")
	isAdmin := s.GetSession("isAdmin") == true
	if !isAdmin {
		clientId = s.GetSession("clientId").(int)
	}
	list, cnt := server.GetTunnel(start, length, taskType, clientId, s.getEscapeString("search"), s.getEscapeString("sort"), s.getEscapeString("order"), isAdmin)
	s.AjaxTable(list, cnt, cnt, nil)
}

func (s *IndexController) Add() {
	if s.Ctx.Request.Method == "GET" {
		s.Data["type"] = s.getEscapeString("type")
		s.Data["client_id"] = s.getEscapeString("client_id")
		s.SetInfo("add tunnel")
		s.display()
		return
	}

	clientId := s.GetIntNoErr("client_id")
	isAdmin := s.GetSession("isAdmin").(bool)
	allowLocal := beego.AppConfig.DefaultBool("allow_user_local", beego.AppConfig.DefaultBool("allow_local_proxy", false)) || isAdmin
	mode := s.getEscapeString("type")
	portSpec := strings.TrimSpace(s.getEscapeString("port"))

	targetStr := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(s.getEscapeString("target"), "\r\n", "\n")))
	if !isAdmin && strings.Contains(targetStr, "bridge://") {
		targetStr = ""
	}

	hasRangeSyntax := strings.Contains(portSpec, ",") || strings.Index(portSpec, "-") > 0
	isRangeMapping := (mode == "tcp" || mode == "udp") && hasRangeSyntax
	var mappings []common.TunnelPortMapping
	if isRangeMapping {
		var err error
		mappings, err = common.ParseTunnelPortMappings(portSpec, targetStr)
		if err != nil {
			s.AjaxErr(err.Error())
			return
		}
	} else {
		port := 0
		if portSpec != "" {
			var parseErr error
			port, parseErr = strconv.Atoi(portSpec)
			if parseErr != nil {
				s.AjaxErr("服务端口必须是整数；只有新增 TCP/UDP 隧道支持端口范围")
				return
			}
		}
		if port <= 0 && mode != file.ModeClientLink {
			port = tool.GenerateServerPort(mode)
		}
		mappings = []common.TunnelPortMapping{{ServerPort: port, Target: targetStr}}
	}

	for _, mapping := range mappings {
		if mode != file.ModeClientLink && !tool.TestServerPort(mapping.ServerPort, mode) {
			s.AjaxErr(fmt.Sprintf("服务端口 %d 无法打开，可能已被占用或不在允许范围内", mapping.ServerPort))
			return
		}
	}

	client, err := file.GetDb().GetClient(clientId)
	if err != nil {
		s.AjaxErr(err.Error())
		return
	}
	if client.MaxTunnelNum != 0 && client.GetTunnelNum()+1 > client.MaxTunnelNum {
		s.AjaxErr("The number of tunnels exceeds the limit")
		return
	}

	destMode := s.GetIntNoErr("dest_acl_mode")
	if destMode != file.AclOff && destMode != file.AclWhitelist && destMode != file.AclBlacklist {
		destMode = file.AclOff
	}
	destRules := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(s.getEscapeString("dest_acl_rules"), "\r\n", "\n")))

	serverIP := s.getEscapeString("server_ip")
	targetType := s.getEscapeString("target_type")
	proxyProtocol := s.GetIntNoErr("proxy_protocol")
	localProxy := (clientId > 0 && s.GetBoolNoErr("local_proxy") && allowLocal) || clientId <= 0
	auth := s.getEscapeString("auth")
	baseRemark := s.getEscapeString("remark")
	password := s.getEscapeString("password")
	localPath := s.getEscapeString("local_path")
	stripPre := s.getEscapeString("strip_pre")
	httpProxy := s.GetBoolNoErr("enable_http")
	socks5Proxy := s.GetBoolNoErr("enable_socks5")
	flowLimit := int64(s.GetIntNoErr("flow_limit"))
	timeLimit := common.GetTimeNoErrByStr(s.getEscapeString("time_limit"))
	rateLimit := s.GetIntNoErr("rate_limit")

	id := int(file.GetDb().JsonDb.GetTaskId())
	t := &file.Tunnel{
		Port:       mappings[0].ServerPort,
		ServerIp:   serverIP,
		Mode:       mode,
		TargetType: targetType,
		Target: &file.Target{
			TargetStr:     targetStr,
			ProxyProtocol: proxyProtocol,
			LocalProxy:    localProxy,
		},
		UserAuth: &file.MultiAccount{
			Content:    auth,
			AccountMap: common.DealMultiUser(auth),
		},
		Id:           id,
		Status:       true,
		Remark:       baseRemark,
		Password:     password,
		LocalPath:    localPath,
		StripPre:     stripPre,
		HttpProxy:    httpProxy,
		Socks5Proxy:  socks5Proxy,
		DestAclMode:  destMode,
		DestAclRules: destRules,
		Flow: &file.Flow{
			FlowLimit: flowLimit,
			TimeLimit: timeLimit,
		},
		RateLimit: rateLimit,
		Client:    client,
	}
	if err := s.applyClientLink(t); err != nil {
		s.AjaxErr(err.Error())
		return
	}
	if isRangeMapping {
		t.Ports = portSpec
	}

	if err := file.GetDb().NewTask(t); err != nil {
		s.AjaxErr(err.Error())
		return
	}
	if err := server.AddTask(t); err != nil {
		_ = file.GetDb().DelTask(t.Id)
		s.AjaxErr(err.Error())
		return
	}

	s.AjaxOkWithId("add success", id)
}

func (s *IndexController) GetOneTunnel() {
	id := s.GetIntNoErr("id")
	data := make(map[string]interface{})
	if t, err := file.GetDb().GetTask(id); err != nil {
		data["code"] = 0
	} else {
		data["code"] = 1
		if t.Mode == file.ModeClientLink {
			t = server.ClientLinkSnapshot(t)
		}
		data["data"] = t
	}
	s.Data["json"] = data
	s.ServeJSON()
}

func (s *IndexController) Edit() {
	id := s.GetIntNoErr("id")
	if s.Ctx.Request.Method == "GET" {
		if t, err := file.GetDb().GetTask(id); err != nil {
			s.error()
			return
		} else {
			s.Data["t"] = t
			if t.UserAuth == nil {
				s.Data["auth"] = ""
			} else {
				s.Data["auth"] = t.UserAuth.Content
			}
		}
		s.SetInfo("edit tunnel")
		s.display()
		return
	}

	current, err := file.GetDb().GetTask(id)
	if err != nil {
		s.error()
		return
	}
	t := current.Clone()

	clientId := s.GetIntNoErr("client_id")
	if client, err := file.GetDb().GetClient(clientId); err != nil {
		s.AjaxErr("modified error,the client is not exist")
		return
	} else {
		if client.Id != current.Client.Id && client.MaxTunnelNum != 0 && client.GetTunnelNum()+1 > client.MaxTunnelNum {
			s.AjaxErr("The number of tunnels exceeds the limit")
			return
		}
		t.Client = client
	}

	isAdmin := s.GetSession("isAdmin").(bool)
	allowLocal := beego.AppConfig.DefaultBool("allow_user_local", beego.AppConfig.DefaultBool("allow_local_proxy", false)) || isAdmin

	targetStr := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(s.getEscapeString("target"), "\r\n", "\n")))
	if !isAdmin && strings.Contains(targetStr, "bridge://") {
		if t.Target != nil {
			targetStr = t.Target.TargetStr
		} else {
			targetStr = ""
		}
	}

	requestedMode := s.getEscapeString("type")
	portSpec := strings.TrimSpace(s.getEscapeString("port"))
	hasRangeSyntax := strings.Contains(portSpec, ",") || strings.Index(portSpec, "-") > 0
	isRangeMapping := (requestedMode == "tcp" || requestedMode == "udp") && hasRangeSyntax
	oldPorts := make(map[int]struct{})
	if requestedMode == current.Mode {
		if ports, parseErr := serverPortsForEdit(current); parseErr == nil {
			for _, port := range ports {
				oldPorts[port] = struct{}{}
			}
		}
	}
	if isRangeMapping {
		mappings, parseErr := common.ParseTunnelPortMappings(portSpec, targetStr)
		if parseErr != nil {
			s.AjaxErr(parseErr.Error())
			return
		}
		for _, mapping := range mappings {
			if _, unchanged := oldPorts[mapping.ServerPort]; !unchanged && !tool.TestServerPort(mapping.ServerPort, requestedMode) {
				s.AjaxErr(fmt.Sprintf("服务端口 %d 无法打开，可能已被占用或不在允许范围内", mapping.ServerPort))
				return
			}
		}
		t.Port = mappings[0].ServerPort
		t.Ports = portSpec
	} else if requestedMode != "secret" && requestedMode != "p2p" {
		editedPort := 0
		if portSpec != "" {
			var parseErr error
			editedPort, parseErr = strconv.Atoi(portSpec)
			if parseErr != nil {
				s.AjaxErr("服务端口必须是整数；只有 TCP/UDP 隧道支持端口范围")
				return
			}
		}
		if editedPort <= 0 && requestedMode != file.ModeClientLink {
			editedPort = tool.GenerateServerPort(requestedMode)
		}
		if _, unchanged := oldPorts[editedPort]; !unchanged && requestedMode != file.ModeClientLink && !tool.TestServerPort(editedPort, requestedMode) {
			s.AjaxErr("The port cannot be opened because it may has been occupied or is no longer allowed.")
			return
		}
		t.Port = editedPort
		t.Ports = ""
	} else {
		t.Ports = ""
	}

	destMode := s.GetIntNoErr("dest_acl_mode")
	if destMode != file.AclOff && destMode != file.AclWhitelist && destMode != file.AclBlacklist {
		destMode = file.AclOff
	}
	destRules := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(s.getEscapeString("dest_acl_rules"), "\r\n", "\n")))

	t.ServerIp = s.getEscapeString("server_ip")
	t.Mode = requestedMode
	t.TargetType = s.getEscapeString("target_type")
	t.Target = &file.Target{TargetStr: targetStr}
	t.UserAuth = &file.MultiAccount{Content: s.getEscapeString("auth"), AccountMap: common.DealMultiUser(s.getEscapeString("auth"))}
	t.Id = id
	t.Password = s.getEscapeString("password")
	t.LocalPath = s.getEscapeString("local_path")
	t.StripPre = s.getEscapeString("strip_pre")
	t.HttpProxy = s.GetBoolNoErr("enable_http")
	t.Socks5Proxy = s.GetBoolNoErr("enable_socks5")
	t.DestAclMode = destMode
	t.DestAclRules = destRules
	t.Remark = s.getEscapeString("remark")
	t.Flow.FlowLimit = int64(s.GetIntNoErr("flow_limit"))
	t.Flow.TimeLimit = common.GetTimeNoErrByStr(s.getEscapeString("time_limit"))
	t.RateLimit = s.GetIntNoErr("rate_limit")
	if s.GetBoolNoErr("flow_reset") {
		t.Flow.ExportFlow = 0
		t.Flow.InletFlow = 0
	}
	t.Target.ProxyProtocol = s.GetIntNoErr("proxy_protocol")
	t.Target.LocalProxy = (clientId > 0 && s.GetBoolNoErr("local_proxy") && allowLocal) || clientId <= 0
	if err := s.applyClientLink(t); err != nil {
		s.AjaxErr(err.Error())
		return
	}
	if err := server.ReplaceTask(id, t, s.GetBoolNoErr("flow_reset")); err != nil {
		s.AjaxErr(err.Error())
		return
	}

	s.AjaxOk("modified success")
}

func serverPortsForEdit(t *file.Tunnel) ([]int, error) {
	if t.Ports == "" || t.Target == nil {
		return []int{t.Port}, nil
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

func (s *IndexController) Stop() {
	id := s.GetIntNoErr("id")
	mode := s.getEscapeString("mode")
	if mode != "" {
		if err := changeStatus(id, mode, "stop"); err != nil {
			s.AjaxErr("stop error")
		}
		s.AjaxOk("stop success")
	}
	if err := server.StopServer(id); err != nil && err.Error() != "task is not running" {
		s.AjaxErr("stop error")
	}
	s.AjaxOk("stop success")
}

func (s *IndexController) Del() {
	id := s.GetIntNoErr("id")
	if err := server.DelTask(id); err != nil {
		s.AjaxErr("delete error")
	}
	s.AjaxOk("delete success")
}

func (s *IndexController) Start() {
	id := s.GetIntNoErr("id")
	mode := s.getEscapeString("mode")
	if mode != "" {
		if err := changeStatus(id, mode, "start"); err != nil {
			s.AjaxErr("start error")
		}
		s.AjaxOk("start success")
	}
	if err := server.StartTask(id); err != nil {
		if errors.Is(err, file.ErrClientLinkRouteCycle) {
			s.AjaxErr(err.Error())
		}
		if err.Error() == "the port open error" {
			s.AjaxErr("The port cannot be opened because it may has been occupied or is no longer allowed.")
		}
		s.AjaxErr("start error")
	}
	s.AjaxOk("start success")
}

func (s *IndexController) Clear() {
	id := s.GetIntNoErr("id")
	mode := s.getEscapeString("mode")
	if mode != "" {
		if err := changeStatus(id, mode, "clear"); err != nil {
			s.AjaxErr("modified fail")
		}
		s.AjaxOk("modified success")
	}
	s.AjaxErr("modified fail")
}

func changeStatus(id int, name, action string) error {
	t, err := file.GetDb().GetTask(id)
	if err != nil {
		return err
	}
	a := strings.ToLower(strings.TrimSpace(action))
	switch name {
	case "http":
		if err := applyBoolAction(&t.HttpProxy, a); err != nil {
			return err
		}
	case "socks5":
		if err := applyBoolAction(&t.Socks5Proxy, a); err != nil {
			return err
		}
	case "flow":
		if a != "clear" {
			return fmt.Errorf("unsupported action %q for %s", a, name)
		}
		t.Flow.ExportFlow = 0
		t.Flow.InletFlow = 0
	case "flow_limit":
		if a != "clear" {
			return fmt.Errorf("unsupported action %q for %s", a, name)
		}
		t.Flow.FlowLimit = 0
	case "time_limit":
		if a != "clear" {
			return fmt.Errorf("unsupported action %q for %s", a, name)
		}
		t.Flow.TimeLimit = common.GetTimeNoErrByStr("")
	default:
		return fmt.Errorf("unknown name: %q", name)
	}
	_ = file.GetDb().UpdateTask(t)
	return nil
}
