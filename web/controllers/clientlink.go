package controllers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/mcmy/nps2/lib/file"
)

func (s *IndexController) applyClientLink(t *file.Tunnel) error {
	if t.Mode != file.ModeClientLink {
		t.TargetClientId, t.TargetPort, t.LinkRateLimit = 0, 0, 0
		t.LinkProtocol, t.LinkCrypt = "", false
		return nil
	}
	if s.GetSession("isAdmin") != true {
		return errors.New("客户端互联仅限管理员配置")
	}
	t.TargetClientId = s.GetIntNoErr("target_client_id")
	t.TargetPort = 0
	if raw := strings.TrimSpace(s.GetString("target_port")); raw != "" {
		port, err := strconv.Atoi(raw)
		if err != nil || port < 1 || port > 65535 {
			return errors.New("目标端口必须在 1 到 65535 之间，或留空使用监听端口")
		}
		t.TargetPort = port
	}
	t.LinkProtocol = strings.ToLower(strings.TrimSpace(s.GetString("link_protocol")))
	t.LinkCrypt = s.GetBoolNoErr("crypt")
	t.LinkRateLimit = 0
	if raw := strings.TrimSpace(s.GetString("link_rate_limit")); raw != "" {
		rate, err := strconv.Atoi(raw)
		if err != nil {
			return errors.New("隧道限速必须是非负整数")
		}
		t.LinkRateLimit = rate
	}
	t.ServerIp = strings.TrimSpace(t.ServerIp)
	if t.ServerIp == "" {
		t.ServerIp = "127.0.0.1"
	}
	if err := t.ValidateClientLink(); err != nil {
		return err
	}
	if _, _, err := file.GetDb().GetClientLinkClients(t); err != nil {
		return err
	}
	t.Target = &file.Target{}
	t.TargetType = t.LinkProtocol
	t.RateLimit = 0
	t.Password = ""
	return nil
}

var clientLinkOrigins = http.NewCrossOriginProtection()

func (s *BaseController) checkClientLinkMutation() {
	switch s.actionName {
	case "add", "edit", "start", "stop", "del", "clear":
	default:
		return
	}
	link := s.GetString("type") == file.ModeClientLink
	if !link && s.actionName != "add" {
		task, err := file.GetDb().GetTask(s.GetIntNoErr("id"))
		link = err == nil && task.Mode == file.ModeClientLink
	}
	if !link {
		return
	}
	if s.GetSession("isAdmin") != true {
		s.CustomAbort(http.StatusForbidden, "administrator access required")
	}
	req := s.Ctx.Request
	if req.Method != http.MethodPost {
		s.CustomAbort(http.StatusMethodNotAllowed, "POST required")
	}
	if err := clientLinkOrigins.Check(req); err != nil {
		s.CustomAbort(http.StatusForbidden, "cross-origin request denied")
	}
}
