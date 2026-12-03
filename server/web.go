package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"

	beego "github.com/beego/beego/v2/server/web"
	beecontext "github.com/beego/beego/v2/server/web/context"
	"github.com/beego/beego/v2/server/web/session"
	"github.com/mcmy/nps2/bridge"
	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/logs"
	"github.com/mcmy/nps2/lib/websession"
	"github.com/mcmy/nps2/server/connection"
	"github.com/mcmy/nps2/server/proxy"
	"github.com/mcmy/nps2/server/tool"
)

// NPS owns the listeners, so initialize the Beego handler before serving them.
var initWebHandler = sync.OnceValues(func() (http.Handler, error) {
	config := beego.BConfig
	if err := beego.AddViewPath(config.WebConfig.ViewsPath); err != nil {
		return nil, fmt.Errorf("initialize web templates: %w", err)
	}

	sessionConfig, err := webSessionConfig(config)
	if err != nil {
		return nil, fmt.Errorf("initialize web sessions: %w", err)
	}
	provider := config.WebConfig.Session.SessionProvider
	managerProvider := provider
	if provider == "file" {
		managerProvider, err = websession.FileProviderName()
		if err != nil {
			return nil, fmt.Errorf("initialize web file sessions: %w", err)
		}
	}
	manager, err := session.NewManager(managerProvider, sessionConfig)
	if err != nil {
		return nil, fmt.Errorf("initialize web sessions: %w", err)
	}
	config.WebConfig.Session.SessionOn = true
	beego.GlobalSessions = manager
	go manager.GC()

	baseURL := beego.AppConfig.DefaultString("web_base_url", "")
	beego.SetStaticPath(baseURL+"/static", filepath.Join(common.GetRunPath(), "web", "static"))
	registerWebErrors()
	if config.EnableGzip {
		beecontext.InitGzip(
			beego.AppConfig.DefaultInt("gzipMinLength", -1),
			beego.AppConfig.DefaultInt("gzipCompressLevel", -1),
			beego.AppConfig.DefaultStrings("includedMethods", []string{http.MethodGet}),
		)
	}
	handlers := beego.BeeApp.Handlers
	handlers.Init()
	if provider == "file" {
		return websession.ProtectFileRequests(handlers, sessionConfig), nil
	}
	return handlers, nil
})

func webSessionConfig(config *beego.Config) (*session.ManagerConfig, error) {
	s := config.WebConfig.Session
	body := beego.AppConfig.DefaultString("sessionConfig", "")
	if body != "" {
		var conf session.ManagerConfig
		if err := json.Unmarshal([]byte(body), &conf); err != nil {
			return nil, err
		}
		return &conf, nil
	}
	return &session.ManagerConfig{
		CookieName:              s.SessionName,
		EnableSetCookie:         s.SessionAutoSetCookie,
		Gclifetime:              s.SessionGCMaxLifetime,
		Secure:                  config.Listen.EnableHTTPS,
		CookieLifeTime:          s.SessionCookieLifeTime,
		ProviderConfig:          filepath.ToSlash(s.SessionProviderConfig),
		DisableHTTPOnly:         s.SessionDisableHTTPOnly,
		Domain:                  s.SessionDomain,
		EnableSidInHTTPHeader:   s.SessionEnableSidInHTTPHeader,
		SessionNameInHTTPHeader: s.SessionNameInHTTPHeader,
		EnableSidInURLQuery:     s.SessionEnableSidInURLQuery,
		CookieSameSite:          s.SessionCookieSameSite,
		SessionIDPrefix:         s.SessionIDPrefix,
	}, nil
}

func registerWebErrors() {
	for _, code := range []int{
		http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden,
		http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusRequestEntityTooLarge,
		http.StatusExpectationFailed, http.StatusUnprocessableEntity, http.StatusInternalServerError,
		http.StatusNotImplemented, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout,
	} {
		key := strconv.Itoa(code)
		if _, registered := beego.ErrorMaps[key]; !registered {
			beego.ErrorHandler(key, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, http.StatusText(code))
			})
		}
	}
}

type WebServer struct {
	proxy.BaseServer
	tcpListener net.Listener
}

func (s *WebServer) Start() error {
	handler, err := initWebHandler()
	if err != nil {
		return err
	}
	ip := connection.WebIp
	p := connection.WebPort

	if tool.WebServerListener != nil {
		_ = tool.WebServerListener.Close()
	}
	lAddr := &net.TCPAddr{IP: net.ParseIP(ip), Port: p}
	virtualListener := conn.NewVirtualListener(lAddr)
	tool.WebServerListener = virtualListener

	errCh := make(chan error, 2)

	go func() {
		errCh <- http.Serve(virtualListener, handler)
	}()

	if p > 0 {
		if l, err := connection.GetWebManagerListener(); err == nil {
			s.tcpListener = l
			go func() {
				if beego.AppConfig.DefaultString("web_open_ssl", "") == "true" {
					keyPath := beego.AppConfig.DefaultString("web_key_file", "")
					certPath := beego.AppConfig.DefaultString("web_cert_file", "")
					errCh <- http.ServeTLS(l, handler, certPath, keyPath)
				} else {
					errCh <- http.Serve(l, handler)
				}
			}()
		} else {
			logs.Error("%v", err)
		}
	} else {
		logs.Info("web_port=0: only virtual listener is active (plain HTTP)")
	}

	return <-errCh
}

func (s *WebServer) Close() error {
	if s.tcpListener != nil {
		_ = s.tcpListener.Close()
	}
	if tool.WebServerListener != nil {
		_ = tool.WebServerListener.Close()
		tool.WebServerListener = nil
	}
	return nil
}

func NewWebServer(bridge *bridge.Bridge) *WebServer {
	s := new(WebServer)
	s.Bridge = bridge
	return s
}
