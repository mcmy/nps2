package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/textproto"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	beego "github.com/beego/beego/v2/server/web"
	beecontext "github.com/beego/beego/v2/server/web/context"
	"github.com/beego/beego/v2/server/web/session"
	"github.com/mcmy/nps2/bridge"
	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/logs"
	"github.com/mcmy/nps2/lib/webbase"
	"github.com/mcmy/nps2/lib/websession"
	"github.com/mcmy/nps2/server/connection"
	"github.com/mcmy/nps2/server/proxy"
	"github.com/mcmy/nps2/server/tool"
)

var webHandlerState struct {
	sync.Mutex
	handler http.Handler
}

// NPS owns the listeners and initializes the Beego handler before serving them.
func initWebHandler() (http.Handler, error) {
	webHandlerState.Lock()
	defer webHandlerState.Unlock()
	if webHandlerState.handler != nil {
		return webHandlerState.handler, nil
	}

	config := beego.BConfig
	if err := beego.AddViewPath(config.WebConfig.ViewsPath); err != nil {
		return nil, fmt.Errorf("initialize web templates: %w", err)
	}

	sessionConfig, err := webSessionConfig(config, beego.AppConfig.DefaultString("sessionConfig", ""))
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
		return nil, fmt.Errorf("initialize web sessions (sessionprovider=%q): %w", provider, err)
	}
	config.WebConfig.Session.SessionOn = true
	beego.GlobalSessions = manager
	go manager.GC()

	baseURL := webbase.Route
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
	webHandlerState.handler = handlers
	if provider == "file" {
		webHandlerState.handler = websession.ProtectFileRequests(handlers, sessionConfig)
	}
	return webHandlerState.handler, nil
}

func webSessionConfig(config *beego.Config, body string) (*session.ManagerConfig, error) {
	s := config.WebConfig.Session
	conf := session.ManagerConfig{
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
	}
	if body != "" {
		override := &session.ManagerConfig{Gclifetime: s.SessionGCMaxLifetime}
		if err := json.Unmarshal([]byte(body), &override); err != nil {
			return nil, fmt.Errorf("sessionConfig: %w", err)
		}
		if override == nil {
			return nil, errors.New("sessionConfig must be a JSON object")
		}
		conf = *override
	}
	if conf.Gclifetime <= 0 || conf.Gclifetime > math.MaxInt64/int64(time.Second) {
		return nil, fmt.Errorf("invalid session GC lifetime %d", conf.Gclifetime)
	}
	if conf.SessionIDLength < 0 {
		return nil, fmt.Errorf("invalid session ID length %d", conf.SessionIDLength)
	}
	if conf.EnableSetCookie {
		if err := (&http.Cookie{Name: conf.CookieName}).Valid(); err != nil {
			return nil, fmt.Errorf("session cookie name: %w", err)
		}
	}
	if conf.EnableSidInHTTPHeader {
		name := conf.SessionNameInHTTPHeader
		if name == "" || name != textproto.CanonicalMIMEHeaderKey(name) {
			return nil, fmt.Errorf("invalid session HTTP header name %q", name)
		}
	}
	return &conf, nil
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
	mu        sync.Mutex
	endpoints []webEndpoint
	virtual   *conn.VirtualListener
	stopAdmin context.CancelFunc
	serving   bool
	closed    bool
	closeOnce sync.Once
	closeErr  error
}

type webEndpoint struct {
	name     string
	listener net.Listener
	handler  *http.Server
}

func (s *WebServer) Prepare() (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return net.ErrClosed
	}
	if s.virtual != nil {
		return nil
	}

	var tlsConfig *tls.Config
	if connection.WebPort != 0 && beego.AppConfig.DefaultBool("web_open_ssl", false) {
		cert, err := tls.LoadX509KeyPair(beego.AppConfig.DefaultString("web_cert_file", ""), beego.AppConfig.DefaultString("web_key_file", ""))
		if err != nil {
			return fmt.Errorf("web TLS certificate (web_cert_file and web_key_file): %w", err)
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}}
	}
	handler, err := initWebHandler()
	if err != nil {
		return err
	}

	var endpoints []webEndpoint
	var adminServer *http.Server
	defer func() {
		if err != nil {
			for _, endpoint := range endpoints {
				_ = endpoint.listener.Close()
			}
		}
	}()
	if connection.WebPort != 0 {
		listener, err := connection.GetWebManagerListener()
		if err != nil {
			return fmt.Errorf("web listener: %w", err)
		}
		endpoints = append(endpoints, webEndpoint{
			name:     "web",
			listener: listener,
			handler:  &http.Server{Handler: handler, TLSConfig: tlsConfig},
		})
	}
	cfg := beego.BConfig.Listen
	if cfg.EnableAdmin {
		addr := cfg.AdminAddr
		if cfg.AdminPort != 0 {
			if strings.HasPrefix(addr, "[") && strings.HasSuffix(addr, "]") {
				host := addr[1 : len(addr)-1]
				ip, parseErr := netip.ParseAddr(host)
				if parseErr != nil || !ip.Is6() {
					return fmt.Errorf("admin listener: invalid bracketed IPv6 address %q", addr)
				}
				addr = host
			}
			addr = net.JoinHostPort(addr, strconv.Itoa(cfg.AdminPort))
		}
		listener, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("admin listener %s: %w", addr, err)
		}
		adminServer = &http.Server{Handler: monitorHandler()}
		endpoints = append(endpoints, webEndpoint{name: "admin", listener: listener, handler: adminServer})
	}
	virtual := conn.NewVirtualListener(&net.TCPAddr{IP: net.ParseIP(connection.WebIp), Port: connection.WebPort})
	endpoints = append(endpoints, webEndpoint{
		name:     "virtual web",
		listener: virtual,
		handler:  &http.Server{Handler: handler},
	})
	if !tool.RegisterWebServerListener(virtual) {
		return errors.New("virtual web listener already active")
	}
	s.virtual = virtual
	if adminServer != nil {
		adminContext, cancel := context.WithCancel(context.Background())
		adminServer.BaseContext = func(net.Listener) context.Context { return adminContext }
		s.stopAdmin = cancel
	}
	s.endpoints = endpoints
	return nil
}

func (s *WebServer) Start() error {
	if err := s.Prepare(); err != nil {
		return err
	}
	return s.Serve()
}

func (s *WebServer) Serve() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	if s.virtual == nil || s.serving {
		s.mu.Unlock()
		return errors.New("web service is not prepared or is already serving")
	}
	s.serving = true
	endpoints := s.endpoints
	s.mu.Unlock()

	if connection.WebPort == 0 {
		logs.Info("web_port=0: management HTTP is available through the virtual listener")
	}
	type outcome struct {
		name string
		err  error
	}
	errCh := make(chan outcome, len(endpoints))
	for _, endpoint := range endpoints {
		if endpoint.name == "admin" {
			logs.Info("monitoring listener started on %s", endpoint.listener.Addr())
		}
		go func() {
			var err error
			if endpoint.handler.TLSConfig != nil {
				err = endpoint.handler.ServeTLS(endpoint.listener, "", "")
			} else {
				err = endpoint.handler.Serve(endpoint.listener)
			}
			errCh <- outcome{endpoint.name, err}
		}()
	}

	result := <-errCh
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	_ = s.Close()
	for range len(endpoints) - 1 {
		<-errCh
	}
	if closed {
		return nil
	}
	return fmt.Errorf("%s listener stopped: %w", result.name, result.err)
}

func (s *WebServer) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		endpoints := s.endpoints
		if s.virtual != nil {
			tool.UnregisterWebServerListener(s.virtual)
		}
		if s.stopAdmin != nil {
			s.stopAdmin()
		}
		s.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		errCh := make(chan error, len(endpoints))
		for _, endpoint := range endpoints {
			// The listener may still be waiting for its Serve goroutine to start.
			_ = endpoint.listener.Close()
			go func() {
				err := endpoint.handler.Shutdown(ctx)
				if err != nil && !errors.Is(err, net.ErrClosed) {
					_ = endpoint.handler.Close()
					errCh <- fmt.Errorf("stop %s listener: %w", endpoint.name, err)
					return
				}
				errCh <- nil
			}()
		}
		for range endpoints {
			s.closeErr = errors.Join(s.closeErr, <-errCh)
		}
	})
	return s.closeErr
}

func NewWebServer(bridge *bridge.Bridge) *WebServer {
	s := new(WebServer)
	s.Bridge = bridge
	return s
}
