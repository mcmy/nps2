package conn

import (
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestGetHostKeepsReadAheadInOrder(t *testing.T) {
	const header = "POST http://example.test/ HTTP/1.1\r\nHost: example.test\r\nContent-Length: 6\r\n\r\n"
	a, b := net.Pipe()
	defer b.Close()
	c := NewConn(a).SetRb([]byte(header[:len(header)-2]), []byte(header[len(header)-2:]+"abc"), []byte("def"))
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	_, addr, rb, req, err := c.GetHost()
	if err != nil || addr != "example.test:80" || string(rb) != header || req.Method != http.MethodPost {
		t.Fatalf("GetHost returned address %q, header %q and request %v, %v", addr, rb, req, err)
	}
	buf := make([]byte, len(header)+6)
	if _, err := io.ReadFull(c.PrependRb(rb), buf); err != nil || string(buf) != header+"abcdef" {
		t.Fatalf("replayed request = %q, %v", buf, err)
	}
}
