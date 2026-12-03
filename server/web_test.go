package server

import (
	"bufio"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	beego "github.com/beego/beego/v2/server/web"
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

func TestStartNPSReportsBadWebCertificateWithoutRegistration(t *testing.T) {
	configureWebTestPorts(t, 12345)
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

func TestWebServerVirtualClose(t *testing.T) {
	configureWebTestPorts(t, 0)
	s := NewWebServer(nil)
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	done := make(chan error, 1)
	go func() { done <- s.Serve() }()

	virtual, err := tool.GetWebServerConn("127.0.0.1:1234")
	if err != nil {
		t.Fatal(err)
	}
	defer virtual.Close()
	_ = virtual.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := virtual.Write([]byte("GET /virtual-web-test HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(virtual), nil)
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

func configureWebTestPorts(t *testing.T, webPort int) {
	t.Helper()
	webIP, oldWebPort := connection.WebIp, connection.WebPort
	listen := beego.BConfig.Listen
	t.Cleanup(func() {
		connection.WebIp, connection.WebPort = webIP, oldWebPort
		beego.BConfig.Listen = listen
	})
	connection.WebIp, connection.WebPort = "127.0.0.1", webPort
}
