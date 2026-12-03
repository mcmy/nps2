package proxy

import (
	"bytes"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/file"
)

type udpEchoBridge struct{ NetBridge }

func (udpEchoBridge) IsServer() bool { return true }
func (udpEchoBridge) SendLinkInfo(_ int, link *conn.Link, _ *file.Tunnel) (net.Conn, error) {
	return net.Dial("udp4", link.Host)
}

func TestUDPListenerHotClientLimit(t *testing.T) {
	echo, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, a, err := echo.ReadFromUDP(buf)
			if err != nil {
				return
			}
			echo.WriteToUDP(buf[:n], a)
		}
	}()
	c := &file.Client{Id: 1, Flow: &file.Flow{}, Cnf: &file.Config{}}
	c.SetRateLimit(0)
	task := &file.Tunnel{Client: c, Flow: &file.Flow{}, Target: &file.Target{TargetStr: echo.LocalAddr().String(), LocalProxy: true}, ServerIp: "127.0.0.1"}
	srv := NewUdpModeServer(udpEchoBridge{}, task, true)
	if err := srv.Prepare(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve() }()
	defer func() { srv.Close(); <-done }()
	dial := func() *net.UDPConn {
		s, err := net.DialUDP("udp4", nil, srv.listener.LocalAddr().(*net.UDPAddr))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	probe := func(s *net.UDPConn, size int, want bool) {
		t.Helper()
		payload := bytes.Repeat([]byte("x"), size)
		if _, err := s.Write(payload); err != nil {
			t.Fatal(err)
		}
		timeout := time.Second
		if !want {
			timeout = 25 * time.Millisecond
		}
		s.SetReadDeadline(time.Now().Add(timeout))
		buf := make([]byte, size)
		n, err := s.Read(buf)
		if !want && errors.Is(err, os.ErrDeadlineExceeded) {
			return
		}
		if !want || err != nil || !bytes.Equal(buf[:n], payload) {
			t.Fatalf("source %v: got %d, %v; want echo %t", s.LocalAddr(), n, err, want)
		}
	}
	old := dial()
	probe(old, 512, true)
	c.SetRateLimit(1)
	probe(old, 512, true)
	probe(old, 1, false)
	fresh := dial()
	probe(fresh, 1, false)
	c.SetRateLimit(1024)
	probe(old, 512, true)
	probe(fresh, 512, true)
	probe(dial(), 512, true)
	c.SetRateLimit(0)
	probe(old, 512, true)
	probe(dial(), 512, true)
}
