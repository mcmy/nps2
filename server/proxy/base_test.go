package proxy

import (
	"bytes"
	"encoding/base64"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/lib/logs"
	"github.com/rs/zerolog"
)

type connWithRemoteAddr struct {
	net.Conn
	remote net.Addr
}

func (c connWithRemoteAddr) RemoteAddr() net.Addr {
	return c.remote
}

func TestClientIPBlacklistDenialOmitsVerifyKey(t *testing.T) {
	var output bytes.Buffer
	previous := logs.Logger
	logs.Logger = zerolog.New(&output)
	t.Cleanup(func() { logs.Logger = previous })

	client := &file.Client{Id: 93, VerifyKey: "synthetic-blacklist-key"}
	if err := client.BlackIpList.Set("192.0.2.0/24\n2001:db8::/32"); err != nil {
		t.Fatal(err)
	}
	proxyConn, peer := net.Pipe()
	defer proxyConn.Close()
	defer peer.Close()
	remote := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 10), Port: 2345}
	server := &BaseServer{}
	if err := server.DealClient(conn.NewConn(connWithRemoteAddr{proxyConn, remote}), client, "", nil, common.CONN_TCP, nil, nil, 0, false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("blacklisted TCP connection should close, got %v", err)
	}
	if !IsIPBlacklisted("[2001:db8::1]:2345", client) || !IsIPBlacklisted("2001:db8::1", client) ||
		IsIPBlacklisted("192.0.3.10:2345", client) {
		t.Fatal("CIDR rules matched incorrect addresses")
	}
	if log := output.String(); !strings.Contains(log, "client=93 ip=192.0.2.10") || strings.Contains(log, client.VerifyKey) {
		t.Fatalf("incorrect blacklist warning: %s", log)
	}
}

func TestCheckFlowAndConnNum(t *testing.T) {
	s := &BaseServer{}

	t.Run("expired service", func(t *testing.T) {
		client := &file.Client{Flow: &file.Flow{TimeLimit: time.Now().Add(-time.Second)}}
		err := s.CheckFlowAndConnNum(client)
		if err == nil || err.Error() != "service access expired" {
			t.Fatalf("CheckFlowAndConnNum() error = %v, want service access expired", err)
		}
	})

	t.Run("traffic limit exceeded", func(t *testing.T) {
		client := &file.Client{Flow: &file.Flow{FlowLimit: 1, ExportFlow: 1 << 20, InletFlow: 1}, MaxConn: 10}
		err := s.CheckFlowAndConnNum(client)
		if err == nil || err.Error() != "traffic limit exceeded" {
			t.Fatalf("CheckFlowAndConnNum() error = %v, want traffic limit exceeded", err)
		}
	})

	t.Run("connection limit exceeded", func(t *testing.T) {
		client := &file.Client{Flow: &file.Flow{}, MaxConn: 1, NowConn: 1}
		err := s.CheckFlowAndConnNum(client)
		if err == nil || err.Error() != "connection limit exceeded" {
			t.Fatalf("CheckFlowAndConnNum() error = %v, want connection limit exceeded", err)
		}
	})

	t.Run("success increments connection count", func(t *testing.T) {
		client := &file.Client{Flow: &file.Flow{}, MaxConn: 2, NowConn: 0}
		err := s.CheckFlowAndConnNum(client)
		if err != nil {
			t.Fatalf("CheckFlowAndConnNum() unexpected error = %v", err)
		}
		if client.NowConn != 1 {
			t.Fatalf("client.NowConn = %d, want 1", client.NowConn)
		}
	})
}

func TestFlowAddAndFlowAddHost(t *testing.T) {
	taskFlow := &file.Flow{}
	hostFlow := &file.Flow{}
	s := &BaseServer{Task: &file.Tunnel{Flow: taskFlow}}
	h := &file.Host{Flow: hostFlow}

	s.FlowAdd(10, 20)
	s.FlowAddHost(h, 30, 40)

	if taskFlow.InletFlow != 10 || taskFlow.ExportFlow != 20 {
		t.Fatalf("task flow mismatch: inlet=%d export=%d", taskFlow.InletFlow, taskFlow.ExportFlow)
	}
	if hostFlow.InletFlow != 30 || hostFlow.ExportFlow != 40 {
		t.Fatalf("host flow mismatch: inlet=%d export=%d", hostFlow.InletFlow, hostFlow.ExportFlow)
	}
}

func TestAuth(t *testing.T) {
	t.Run("auth success", func(t *testing.T) {
		s := &BaseServer{}
		r := httptest.NewRequest("GET", "http://example.com", nil)
		r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("user:pass")))

		if err := s.Auth(r, nil, "user", "pass", nil, nil); err != nil {
			t.Fatalf("Auth() unexpected error = %v", err)
		}
	})

	t.Run("auth failure writes unauthorized bytes and closes conn", func(t *testing.T) {
		s := &BaseServer{}
		r := httptest.NewRequest("GET", "http://example.com", nil)
		r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("bad:creds")))

		serverSide, clientSide := net.Pipe()
		defer func() { _ = clientSide.Close() }()
		c := conn.NewConn(serverSide)
		errCh := make(chan error, 1)
		go func() {
			errCh <- s.Auth(r, c, "user", "pass", nil, nil)
		}()

		buf := make([]byte, len(common.UnauthorizedBytes))
		if _, err := io.ReadFull(clientSide, buf); err != nil {
			t.Fatalf("Read() unauthorized bytes error = %v", err)
		}
		if got := string(buf); got != common.UnauthorizedBytes {
			t.Fatalf("unauthorized bytes = %q, want %q", got, common.UnauthorizedBytes)
		}

		err := <-errCh
		if err == nil || err.Error() != "401 Unauthorized" {
			t.Fatalf("Auth() error = %v, want 401 Unauthorized", err)
		}
	})
}

func TestWriteConnFail(t *testing.T) {
	s := &BaseServer{ErrorContent: []byte("detail")}
	serverSide, clientSide := net.Pipe()
	defer func() { _ = clientSide.Close() }()
	go s.writeConnFail(serverSide)

	buf := make([]byte, len(common.ConnectionFailBytes)+len(s.ErrorContent))
	if _, err := io.ReadFull(clientSide, buf); err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	want := common.ConnectionFailBytes + "detail"
	if got := string(buf); got != want {
		t.Fatalf("writeConnFail() bytes = %q, want %q", got, want)
	}

	_ = serverSide.Close()
}

func TestCheckFlowAndConnNumAtTrafficLimitBoundary(t *testing.T) {
	s := &BaseServer{}
	client := &file.Client{Flow: &file.Flow{FlowLimit: 1, ExportFlow: 1 << 20, InletFlow: 0}, MaxConn: 2}

	err := s.CheckFlowAndConnNum(client)
	if err != nil {
		t.Fatalf("CheckFlowAndConnNum() unexpected error = %v", err)
	}
	if client.NowConn != 1 {
		t.Fatalf("client.NowConn = %d, want 1", client.NowConn)
	}
}

func TestAuthWithMultiAccount(t *testing.T) {
	s := &BaseServer{}
	r := httptest.NewRequest("GET", "http://example.com", nil)
	r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("worker:p@ss")))
	multi := &file.MultiAccount{AccountMap: map[string]string{"worker": "p@ss"}}

	if err := s.Auth(r, nil, "", "", multi, nil); err != nil {
		t.Fatalf("Auth() with multi-account unexpected error = %v", err)
	}
}

func TestWriteConnFailWithNilErrorContent(t *testing.T) {
	s := &BaseServer{}
	serverSide, clientSide := net.Pipe()
	defer func() { _ = clientSide.Close() }()
	go s.writeConnFail(serverSide)

	buf := make([]byte, len(common.ConnectionFailBytes))
	if _, err := io.ReadFull(clientSide, buf); err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if got := string(buf); !strings.HasPrefix(got, common.ConnectionFailBytes) {
		t.Fatalf("writeConnFail() bytes = %q, want prefix %q", got, common.ConnectionFailBytes)
	}

	_ = serverSide.Close()
}
