package server

import (
	"bufio"
	"bytes"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	beego "github.com/beego/beego/v2/server/web"
	"github.com/beego/beego/v2/server/web/session"
	"github.com/mcmy/nps2/lib/websession"
	"github.com/mcmy/nps2/server/connection"
	"github.com/mcmy/nps2/server/tool"
)

func TestWebSessionConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		config string
		want   string
	}{
		{`{bad json`, "sessionConfig"},
		{"null", "sessionConfig must be a JSON object"},
		{`{"gclifetime":0}`, "GC lifetime"},
		{`{"sessionIDLength":-1}`, "session ID length"},
		{`{"EnableSidInHTTPHeader":true,"SessionNameInHTTPHeader":"lowercase"}`, "HTTP header name"},
	} {
		if _, err := webSessionConfig(beego.BConfig, tc.config); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("webSessionConfig(%q) error = %v, want %q", tc.config, err, tc.want)
		}
	}
}

func TestWebFileSessionUpgrade(t *testing.T) {
	name, err := websession.FileProviderName()
	if err != nil {
		t.Fatal(err)
	}
	for _, storage := range []string{"default", "relative", "absolute", "sessionConfig"} {
		t.Run(storage, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			config := *beego.BConfig
			settings := &config.WebConfig.Session
			settings.SessionName = "test-session"
			settings.SessionAutoSetCookie = true
			settings.SessionGCMaxLifetime = 3600
			settings.SessionProviderConfig = ""
			base, override := "", ""
			switch storage {
			case "relative":
				base = "relative-sessions"
				settings.SessionProviderConfig = base
			case "absolute":
				base = filepath.Join(root, "absolute-sessions")
				settings.SessionProviderConfig = base
			case "sessionConfig":
				base = "override-sessions"
				settings.SessionProviderConfig = "unused"
				override = `{"cookieName":"override-session","enableSetCookie":true,"providerConfig":"override-sessions"}`
			}

			const oldSID = "old-session"
			oldFile := filepath.Join(base, "o", "l", oldSID)
			if err := os.MkdirAll(filepath.Dir(oldFile), 0700); err != nil {
				t.Fatal(err)
			}
			oldData, err := session.EncodeGob(map[interface{}]interface{}{"username": "old-user"})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(oldFile, oldData, 0600); err != nil {
				t.Fatal(err)
			}
			expired := time.Now().Add(-2 * time.Hour)
			if err := os.Chtimes(oldFile, expired, expired); err != nil {
				t.Fatal(err)
			}

			newManager := func() (*session.Manager, *session.ManagerConfig) {
				conf, err := webSessionConfig(&config, override)
				if err != nil {
					t.Fatal(err)
				}
				manager, err := session.NewManager(name, conf)
				if err != nil {
					t.Fatal(err)
				}
				return manager, conf
			}
			ctx := t.Context()
			manager, conf := newManager()
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.AddCookie(&http.Cookie{Name: conf.CookieName, Value: oldSID})
			rec := httptest.NewRecorder()
			store, err := manager.SessionStart(rec, req)
			if err != nil {
				t.Fatal(err)
			}
			newSID := store.SessionID(ctx)
			if newSID == oldSID || store.Get(ctx, "username") != nil {
				t.Fatal("old cookie did not receive a new anonymous session")
			}
			cookies := rec.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Name != conf.CookieName {
				t.Fatalf("missing replacement session cookie: %v", cookies)
			}
			if err := store.Set(ctx, "username", "current-user"); err != nil {
				t.Fatal(err)
			}
			if err := store.Set(ctx, "auth", true); err != nil {
				t.Fatal(err)
			}
			store.SessionRelease(ctx, rec)
			newFile := filepath.Join(base, "nps-session-v2", newSID[:1], newSID[1:2], newSID)
			if _, err := os.Stat(newFile); err != nil {
				t.Fatal(err)
			}

			restarted, _ := newManager()
			restarted.GetProvider().SessionGC(ctx)
			req = httptest.NewRequest(http.MethodGet, "/", nil)
			req.AddCookie(cookies[0])
			resumed, err := restarted.SessionStart(httptest.NewRecorder(), req)
			if err != nil {
				t.Fatal(err)
			}
			if resumed.SessionID(ctx) != newSID || resumed.Get(ctx, "auth") != true || resumed.Get(ctx, "username") != "current-user" {
				t.Fatal("current session did not survive manager reinitialization")
			}
			if got, err := os.ReadFile(oldFile); err != nil || !bytes.Equal(got, oldData) {
				t.Fatalf("old session file changed after migration and GC: %v", err)
			}
		})
	}
}

func TestWebServerPreparationRollsBackOnAdminBindFailure(t *testing.T) {
	blocked := listenWebTestPort(t)
	available := listenWebTestPort(t)
	webPort := available.Addr().(*net.TCPAddr).Port
	if err := available.Close(); err != nil {
		t.Fatal(err)
	}
	configureWebTestPorts(t, webPort, blocked.Addr().(*net.TCPAddr).Port)

	s := NewWebServer(nil)
	if err := s.Prepare(); err == nil || !strings.Contains(err.Error(), "admin listener") {
		t.Fatalf("Prepare() error = %v, want admin listener error", err)
	}
	if conn, err := tool.GetWebServerConn("127.0.0.1:1234"); err == nil {
		_ = conn.Close()
		t.Fatal("Prepare() published a virtual listener after a bind failure")
	}
	rebound, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: webPort})
	if err != nil {
		t.Fatalf("Prepare() left its Web listener bound: %v", err)
	}
	_ = rebound.Close()
}

func TestStartNPSReportsBadWebCertificateWithoutRegistration(t *testing.T) {
	configureWebTestPorts(t, 12345, 0)
	oldSSL := beego.AppConfig.DefaultString("web_open_ssl", "")
	oldCert := beego.AppConfig.DefaultString("web_cert_file", "")
	oldKey := beego.AppConfig.DefaultString("web_key_file", "")
	for key, value := range map[string]string{
		"web_open_ssl":  "true",
		"web_cert_file": "",
		"web_key_file":  "",
	} {
		if err := beego.AppConfig.Set(key, value); err != nil {
			t.Fatal(err)
		}
	}
	oldBridge := Bridge
	t.Cleanup(func() {
		Bridge = oldBridge
		_ = beego.AppConfig.Set("web_open_ssl", oldSSL)
		_ = beego.AppConfig.Set("web_cert_file", oldCert)
		_ = beego.AppConfig.Set("web_key_file", oldKey)
	})

	if web, err := StartNPS(30); web != nil || err == nil || !strings.Contains(err.Error(), "web TLS certificate") {
		t.Fatalf("StartNPS() = %v, %v, want Web TLS certificate error", web, err)
	}
	if _, ok := RunList.Load(0); ok {
		t.Fatal("StartNPS() registered a failed service")
	}
}

func TestWebServerAdminListenerAddress(t *testing.T) {
	for _, tc := range []struct {
		name         string
		adminAddr    string
		host         string
		separatePort bool
	}{
		{"BracketedIPv6", "[::1]", "::1", true},
		{"BracketedIPv6WithZone", "[::1%0]", "::1", true},
		{"BareIPv6", "::1", "::1", true},
		{"IPv4", "127.0.0.1", "127.0.0.1", true},
		{"FullIPv6Address", "[::1]:0", "::1", false},
		{"FullIPv4Address", "127.0.0.1:0", "127.0.0.1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ip := net.ParseIP(tc.host)
			probe, err := net.ListenTCP("tcp", &net.TCPAddr{IP: ip})
			if ip.To4() == nil && (errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EPROTONOSUPPORT)) {
				t.Skipf("IPv6 loopback unavailable: %v", err)
			}
			if err != nil {
				t.Fatal(err)
			}
			adminPort := 0
			if tc.separatePort {
				adminPort = probe.Addr().(*net.TCPAddr).Port
			}
			if err := probe.Close(); err != nil {
				t.Fatal(err)
			}
			configureWebTestPorts(t, 0, adminPort)
			beego.BConfig.Listen.AdminAddr = tc.adminAddr

			s := NewWebServer(nil)
			t.Cleanup(func() { _ = s.Close() })
			if err := s.Prepare(); err != nil {
				t.Fatalf("Prepare() error = %v", err)
			}
			if len(s.endpoints) == 0 || s.endpoints[0].name != "admin" {
				t.Fatal("Prepare() did not create an admin listener")
			}
			addr := s.endpoints[0].listener.Addr().(*net.TCPAddr)
			if !addr.IP.Equal(ip) || addr.Port == 0 || (tc.separatePort && addr.Port != adminPort) {
				t.Fatalf("admin listener address = %s with AdminAddr %q and AdminPort %d", addr, tc.adminAddr, adminPort)
			}
		})
	}
}

func TestWebServerRejectsInvalidBracketedAdminAddress(t *testing.T) {
	probe := listenWebTestPort(t)
	adminPort := probe.Addr().(*net.TCPAddr).Port
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"[]", "[localhost]", "[127.0.0.1]", "[::1"} {
		t.Run(addr, func(t *testing.T) {
			configureWebTestPorts(t, 0, adminPort)
			beego.BConfig.Listen.AdminAddr = addr

			s := NewWebServer(nil)
			t.Cleanup(func() { _ = s.Close() })
			if err := s.Prepare(); err == nil || !strings.Contains(err.Error(), "admin listener") {
				t.Fatalf("Prepare() error = %v, want admin listener error", err)
			}
		})
	}
}

func TestWebServerVirtualAndMonitorClose(t *testing.T) {
	configureWebTestPorts(t, 0, 0)
	s := NewWebServer(nil)
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	adminAddr := s.endpoints[0].listener.Addr().String()
	done := make(chan error, 1)
	go func() { done <- s.Serve() }()

	client := http.Client{Timeout: 2 * time.Second}
	res, err := client.Get("http://" + adminAddr + "/healthcheck?json=true")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("unexpected healthcheck response: %s %s", res.Status, res.Header.Get("Content-Type"))
	}

	virtual, err := tool.GetWebServerConn("127.0.0.1:1234")
	if err != nil {
		t.Fatal(err)
	}
	defer virtual.Close()
	_ = virtual.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := virtual.Write([]byte("GET /virtual-web-test HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	res, err = http.ReadResponse(bufio.NewReader(virtual), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if err := s.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve() returned error on shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve() still running after Close")
	}
	if _, err := tool.GetWebServerConn("127.0.0.1:1234"); err == nil {
		t.Fatal("virtual listener still available after Close")
	}
	if err := s.Prepare(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Prepare() after Close error = %v, want net.ErrClosed", err)
	}
}

func listenWebTestPort(t *testing.T) *net.TCPListener {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func configureWebTestPorts(t *testing.T, webPort, adminPort int) {
	t.Helper()
	webIP, oldWebPort := connection.WebIp, connection.WebPort
	listen := beego.BConfig.Listen
	t.Cleanup(func() {
		connection.WebIp, connection.WebPort = webIP, oldWebPort
		beego.BConfig.Listen = listen
	})
	connection.WebIp, connection.WebPort = "127.0.0.1", webPort
	beego.BConfig.Listen.EnableAdmin = true
	beego.BConfig.Listen.AdminAddr = "127.0.0.1"
	beego.BConfig.Listen.AdminPort = adminPort
	if adminPort == 0 {
		beego.BConfig.Listen.AdminAddr = "127.0.0.1:0"
	}
}
