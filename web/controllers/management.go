package controllers

import (
	"bytes"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/crypt"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/lib/webbase"
	"github.com/mcmy/nps2/server"
)

// ManagementController serves the migrated UI shell. Data and mutations stay
// on the existing Beego controller endpoints.
type ManagementController struct {
	beego.Controller
}

func (s *ManagementController) Index() {
	filename := filepath.Join(common.GetRunPath(), "web", "static", "app", "index.html")
	body, err := os.ReadFile(filename)
	if err != nil {
		s.CustomAbort(http.StatusNotFound, "management UI is not installed")
		return
	}
	base := html.EscapeString(webbase.URL)
	cacheVersion := server.GetVersion()
	body = bytes.ReplaceAll(body, []byte(`/static/app/assets/app.css`), []byte(`/static/app/assets/app.css?v=`+cacheVersion))
	body = bytes.ReplaceAll(body, []byte(`/static/app/assets/app.js`), []byte(`/static/app/assets/app.js?v=`+cacheVersion))
	body = bytes.ReplaceAll(body, []byte(`/static/app/assets/client.js`), []byte(`/static/app/assets/client.js?v=`+cacheVersion))
	// Apply both prefix substitutions in one pass so inserted URLs stay intact.
	prefixes := strings.NewReplacer("__NPS_BASE__", base, `"/static/app/`, `"`+base+`/static/app/`)
	s.Ctx.Output.ContentType("text/html")
	s.Ctx.Output.Body([]byte(prefixes.Replace(string(body))))
}

// Meta exposes only the existing login protocol state needed by the new UI.
// Authentication itself is still handled by LoginController.Verify.
func (s *ManagementController) Meta() {
	loginWithoutCredentials(&s.Controller)

	nonce := crypt.GetRandomString(16)
	s.SetSession("login_nonce", nonce)
	publicKey, _ := crypt.GetRSAPublicKeyPEM()
	base := webbase.URL
	basePath := func(path string) string { return base + path }
	// Publish the legacy controller surface in the action catalog consumed by
	// the migrated UI. The handlers remain responsible for the existing
	// session and per-client authorization checks.
	actions := []map[string]interface{}{
		{"resource": "clients", "action": "list", "method": "POST", "path": basePath("/client/list")},
		{"resource": "clients", "action": "read", "method": "POST", "path": basePath("/client/getclient?id={id}")},
		{"resource": "clients", "action": "create", "method": "POST", "path": basePath("/client/add")},
		{"resource": "clients", "action": "update", "method": "POST", "path": basePath("/client/edit?id={id}")},
		{"resource": "clients", "action": "delete", "method": "POST", "path": basePath("/client/del?id={id}")},
		{"resource": "clients", "action": "status", "method": "POST", "path": basePath("/client/changestatus?id={id}")},
		{"resource": "clients", "action": "clear", "method": "POST", "path": basePath("/client/clear?id={id}")},
		{"resource": "clients", "action": "ping", "method": "POST", "path": basePath("/client/pingclient?id={id}")},
		{"resource": "clients", "action": "qrcode", "method": "GET", "path": basePath("/client/qr")},
		{"resource": "tunnels", "action": "list", "method": "POST", "path": basePath("/index/gettunnel")},
		{"resource": "tunnels", "action": "read", "method": "POST", "path": basePath("/index/getonetunnel?id={id}")},
		{"resource": "tunnels", "action": "create", "method": "POST", "path": basePath("/index/add")},
		{"resource": "tunnels", "action": "update", "method": "POST", "path": basePath("/index/edit?id={id}")},
		{"resource": "tunnels", "action": "delete", "method": "POST", "path": basePath("/index/del?id={id}")},
		{"resource": "tunnels", "action": "start", "method": "POST", "path": basePath("/index/start?id={id}")},
		{"resource": "tunnels", "action": "stop", "method": "POST", "path": basePath("/index/stop?id={id}")},
		{"resource": "tunnels", "action": "clear", "method": "POST", "path": basePath("/index/clear?id={id}&mode=flow")},
		{"resource": "hosts", "action": "list", "method": "POST", "path": basePath("/index/hostlist")},
		{"resource": "hosts", "action": "read", "method": "POST", "path": basePath("/index/gethost?id={id}")},
		{"resource": "hosts", "action": "create", "method": "POST", "path": basePath("/index/addhost")},
		{"resource": "hosts", "action": "update", "method": "POST", "path": basePath("/index/edithost?id={id}")},
		{"resource": "hosts", "action": "delete", "method": "POST", "path": basePath("/index/delhost?id={id}")},
		{"resource": "hosts", "action": "start", "method": "POST", "path": basePath("/index/starthost?id={id}")},
		{"resource": "hosts", "action": "stop", "method": "POST", "path": basePath("/index/stophost?id={id}")},
		{"resource": "hosts", "action": "clear", "method": "POST", "path": basePath("/index/clearhost?id={id}&mode=flow")},
	}
	// These endpoints belong to the legacy administrator surface. Keep them
	// out of the catalog for regular users so the UI cannot expose controls
	// they are not allowed to execute.
	authenticated := s.GetSession("auth") == true
	isAdmin := authenticated && s.GetSession("isAdmin") == true
	if isAdmin {
		actions = append(actions,
			map[string]interface{}{"resource": "settings_global", "action": "read", "method": "GET", "path": basePath("/management/global")},
			map[string]interface{}{"resource": "settings_global", "action": "update", "method": "POST", "path": basePath("/management/global")},
			map[string]interface{}{"resource": "security_bans", "action": "list", "method": "POST", "path": basePath("/global/banlist")},
			map[string]interface{}{"resource": "security_bans", "action": "delete", "method": "POST", "path": basePath("/global/unban")},
			map[string]interface{}{"resource": "security_bans", "action": "delete_all", "method": "POST", "path": basePath("/global/unbanall")},
			map[string]interface{}{"resource": "security_bans", "action": "clean", "method": "POST", "path": basePath("/global/banclean")},
		)
	}
	meta := map[string]interface{}{
		"app": map[string]interface{}{"name": "NPS", "version": server.GetVersion()},
		"session": map[string]interface{}{
			"authenticated": authenticated,
			"is_admin":      isAdmin,
			"username":      s.GetSession("username"),
		},
		"public_key":  publicKey,
		"login_nonce": nonce,
		"login_delay": BanTime * 1000,
		"totp_len":    crypt.TotpLen,
		"pow_bits":    powBits,
		"pow_enable":  forcePow,
		"captcha":     nil,
		"actions":     actions,
		"routes": map[string]interface{}{
			"meta": base + "/management/meta", "session": base + "/login/verify",
			"logout": base + "/login/out", "overview": base + "/index/stats",
			"clients": base + "/client/list",
		},
		"features": map[string]interface{}{
			"allow_user_register":        false,
			"allow_user_login":           beego.AppConfig.DefaultBool("allow_user_login", true),
			"allow_user_change_username": beego.AppConfig.DefaultBool("allow_user_change_username", false),
			"allow_user_local":           beego.AppConfig.DefaultBool("allow_user_local", beego.AppConfig.DefaultBool("allow_local_proxy", false)),
			"allow_secret_link":          beego.AppConfig.DefaultBool("allow_secret_link", false),
			"allow_flow_limit":           beego.AppConfig.DefaultBool("allow_flow_limit", false),
			"allow_rate_limit":           beego.AppConfig.DefaultBool("allow_rate_limit", false),
			"allow_time_limit":           beego.AppConfig.DefaultBool("allow_time_limit", false),
			"allow_connection_num_limit": beego.AppConfig.DefaultBool("allow_connection_num_limit", false),
			"allow_multi_ip":             beego.AppConfig.DefaultBool("allow_multi_ip", false),
			"allow_tunnel_num_limit":     beego.AppConfig.DefaultBool("allow_tunnel_num_limit", false),
			"allow_local_proxy":          beego.AppConfig.DefaultBool("allow_local_proxy", false),
		},
	}
	if beego.AppConfig.DefaultBool("open_captcha", false) && cpt != nil {
		if id, err := cpt.CreateCaptcha(); err == nil {
			meta["captcha"] = map[string]interface{}{"id": id, "url": base + "/captcha/" + id + ".png"}
		}
	}
	s.Data["json"] = meta
	s.ServeJSON()
}

// Global returns the small, administrator-editable portion of the legacy
// global configuration in the shape consumed by the migrated UI.
func (s *ManagementController) Global() {
	if s.GetSession("auth") != true || s.GetSession("isAdmin") != true {
		s.CustomAbort(http.StatusForbidden, "administrator access required")
		return
	}
	switch s.Ctx.Request.Method {
	case http.MethodGet:
		global := file.GetDb().GetGlobal()
		rules := ""
		if global != nil {
			rules = global.BlackIpList.Text("\n")
		}
		s.Data["json"] = map[string]interface{}{"item": map[string]interface{}{"entry_acl_mode": 0, "entry_acl_rules": rules}}
	case http.MethodPost:
		if err := file.GetDb().SaveGlobal(s.GetString("entry_acl_rules")); err != nil {
			s.Data["json"] = map[string]interface{}{"status": 0, "msg": err.Error()}
		} else {
			s.Data["json"] = map[string]interface{}{"status": 1, "msg": "save success"}
		}
	default:
		s.Ctx.Output.Header("Allow", "GET, POST")
		s.Ctx.ResponseWriter.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s.ServeJSON()
}
