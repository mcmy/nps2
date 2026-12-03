package proxy

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/lib/rate"
)

type httpIngressBridge struct {
	NetBridge
	server bool
	dial   func(*conn.Link) (net.Conn, error)
}

func (b httpIngressBridge) IsServer() bool { return b.server }

func (b httpIngressBridge) SendLinkInfo(_ int, link *conn.Link, _ *file.Tunnel) (net.Conn, error) {
	return b.dial(link)
}

func TestMixHTTPIngress(t *testing.T) {
	for _, tc := range []struct {
		name      string
		server    bool
		uploadBPS int64
	}{
		{"legacy NPC and virtual frontend", true, 1024},
		{"negotiated secret upload", false, 2048},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const addr = "backend.example:80"
				requestBody := strings.Repeat("a", 256)
				requestHeader := fmt.Sprintf("POST http://%s/ HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\nX-Padding: %s\r\n\r\n", addr, addr, len(requestBody), strings.Repeat("b", 512))
				responseBody := strings.Repeat("c", 1024)
				response := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(responseBody), responseBody)
				client := &file.Client{Id: 10, Cnf: &file.Config{}, Flow: &file.Flow{}}
				task := &file.Tunnel{Id: 321, Mode: "mixProxy", HttpProxy: true, RateLimit: 1, Client: client, Flow: &file.Flow{}, Target: &file.Target{}}
				bridge := httpIngressBridge{server: tc.server, dial: func(link *conn.Link) (net.Conn, error) {
					if link.Host != addr || len(link.Ingress) != 1 || link.Ingress[0].Key != "task/321/download" || link.Ingress[0].BytesPerSecond != 1024 {
						return nil, fmt.Errorf("unexpected backend link: %+v", link)
					}
					if !tc.server {
						link.Option.IngressAck = true
						link.Ingress = []rate.Budget{{Key: "test/mix/secret/upload", BytesPerSecond: tc.uploadBPS}}
					}
					upstream, backend := net.Pipe()
					go func() {
						defer backend.Close()
						req, err := http.ReadRequest(bufio.NewReader(backend))
						if err != nil {
							t.Error(err)
							return
						}
						body, err := io.ReadAll(req.Body)
						if err != nil || string(body) != requestBody {
							t.Errorf("backend received %d request body bytes, %v", len(body), err)
							return
						}
						_, _ = io.WriteString(backend, response)
					}()
					return upstream, nil
				}}
				srv := NewTunnelModeServer(ProcessMix, bridge, task, false)
				c, err := srv.DialVirtual("127.0.0.1:12345")
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					_ = c.Close()
					_ = srv.Close()
					// Allow the single-connection HTTP server's idle shutdown to run.
					time.Sleep(31 * time.Second)
				}()
				start := time.Now()
				_ = c.SetDeadline(start.Add(5 * time.Second))
				if _, err := io.WriteString(c, requestHeader+requestBody); err != nil {
					t.Fatal(err)
				}
				resp, err := http.ReadResponse(bufio.NewReader(c), nil)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				if err != nil || resp.StatusCode != http.StatusOK || string(body) != responseBody {
					t.Fatalf("got status %d and %d response bytes, %v", resp.StatusCode, len(body), err)
				}
				want := time.Duration(len(requestHeader)+len(requestBody)) * time.Second / time.Duration(tc.uploadBPS)
				if elapsed := time.Since(start); elapsed < want-40*time.Millisecond || elapsed > want+60*time.Millisecond {
					t.Fatalf("request and response took %v, expected about %v for one upload charge", elapsed, want)
				}
				task.Flow.RLock()
				defer task.Flow.RUnlock()
				if task.Flow.InletFlow <= int64(len(requestBody)) || task.Flow.ExportFlow != int64(len(response)) {
					t.Fatalf("task flow = %d in, %d out", task.Flow.InletFlow, task.Flow.ExportFlow)
				}
			})
		})
	}
}

func TestMixHTTPConnectPreservesEarlyTunnelData(t *testing.T) {
	const addr = "backend.example:443"
	const header = "CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n\r\n"
	const early = "\x16\x03\x01\r\n\r\n\x00early tunnel data"
	const later = "\x00later tunnel data"
	const response = "backend reply"
	client := &file.Client{Id: 10, Cnf: &file.Config{}, Flow: &file.Flow{}}
	task := &file.Tunnel{Id: 322, Mode: "mixProxy", HttpProxy: true, RateLimit: 64, Client: client, Flow: &file.Flow{}, Target: &file.Target{}}
	backendResult := make(chan error, 1)
	bridge := httpIngressBridge{server: true, dial: func(link *conn.Link) (net.Conn, error) {
		if link.Host != addr {
			return nil, fmt.Errorf("unexpected backend address %q", link.Host)
		}
		upstream, backend := net.Pipe()
		_ = backend.SetDeadline(time.Now().Add(2 * time.Second))
		go func() {
			defer backend.Close()
			buf := make([]byte, len(early)+len(later))
			if _, err := io.ReadFull(backend, buf); err != nil || string(buf) != early+later {
				backendResult <- fmt.Errorf("backend received %q, %v", buf, err)
				return
			}
			_, err := io.WriteString(backend, response)
			backendResult <- err
		}()
		return upstream, nil
	}}
	srv := NewTunnelModeServer(ProcessMix, bridge, task, false)
	defer srv.Close()
	c, err := srv.DialVirtual("127.0.0.1:12345")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.WriteString(c, header+early); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(c)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT response = %v, %v", resp, err)
	}
	if _, err := io.WriteString(c, later); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(response))
	if _, err := io.ReadFull(reader, buf); err != nil || string(buf) != response {
		t.Fatalf("tunnel response = %q, %v", buf, err)
	}
	if err := <-backendResult; err != nil {
		t.Fatal(err)
	}
}
