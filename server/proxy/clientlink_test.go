package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/lib/rate"
)

func TestClientLinkCopiesWholeDatagramsAndAccountsPayload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	peerA, source := net.Pipe()
	peerB, target := net.Pipe()
	defer peerA.Close()
	defer source.Close()
	defer peerB.Close()
	defer target.Close()
	for _, c := range []net.Conn{peerA, source, peerB, target} {
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	}
	packets := [][]byte{nil, bytes.Repeat([]byte{0x5a}, 60_000), []byte("next datagram")}
	sender, receiver := conn.WrapFramed(peerA), conn.WrapFramed(peerB)
	flows := [3]*file.Flow{{}, {}, {}}
	relayed := make(chan error, 1)
	go func() {
		relayed <- copyClientLink(ctx, conn.WrapFramed(target), conn.WrapFramed(source), true, true, [3]*rate.Rate{}, flows)
	}()
	go func() {
		defer peerA.Close()
		for _, packet := range packets {
			if _, err := sender.Write(packet); err != nil {
				return
			}
		}
	}()
	buf := make([]byte, conn.MaxFramePayload)
	var bytesIn int64
	for _, want := range packets {
		n, err := receiver.Read(buf)
		if err != nil || !bytes.Equal(buf[:n], want) {
			t.Fatalf("received %d bytes, want %d, err = %v", n, len(want), err)
		}
		bytesIn += int64(n)
	}
	if err := <-relayed; !errors.Is(err, io.EOF) {
		t.Fatalf("relay returned %v, want EOF", err)
	}
	if flows[0].InletFlow != bytesIn || flows[0].ExportFlow != 0 {
		t.Fatalf("task flow = %d/%d, want %d/0", flows[0].InletFlow, flows[0].ExportFlow, bytesIn)
	}
	if flows[1].InletFlow != 0 || flows[1].ExportFlow != bytesIn {
		t.Fatalf("source flow = %d/%d, want 0/%d", flows[1].InletFlow, flows[1].ExportFlow, bytesIn)
	}
	if flows[2].InletFlow != bytesIn || flows[2].ExportFlow != 0 {
		t.Fatalf("target flow = %d/%d, want %d/0", flows[2].InletFlow, flows[2].ExportFlow, bytesIn)
	}
}

func TestClientLinkSharesBandwidthBetweenDirections(t *testing.T) {
	limiter := rate.NewRate(1024)
	defer limiter.Stop()
	limits := [3]*rate.Rate{limiter}
	flows := [3]*file.Flow{{}, {}, {}}
	burst := bytes.NewReader(make([]byte, 2048))
	if err := copyClientLink(context.Background(), io.Discard, burst, false, true, limits, flows); !errors.Is(err, io.EOF) {
		t.Fatalf("first direction returned %v, want EOF", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	reply := bytes.NewReader(make([]byte, 32*1024))
	if err := copyClientLink(ctx, io.Discard, reply, false, false, limits, flows); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("reverse direction returned %v, want rate wait canceled", err)
	}
	if flows[0].InletFlow != 2048 || flows[0].ExportFlow != 0 {
		t.Fatalf("task flow = %d/%d, want 2048/0", flows[0].InletFlow, flows[0].ExportFlow)
	}
}

func TestClientLinkChecksBothEndpointFlowLimits(t *testing.T) {
	for _, endpoint := range []int{1, 2} {
		flows := [3]*file.Flow{{}, {}, {}}
		flows[endpoint].FlowLimit = 1
		flows[endpoint].InletFlow = 1 << 20
		payload := bytes.NewBufferString("payload")
		err := copyClientLink(context.Background(), io.Discard, payload, false, true, [3]*rate.Rate{}, flows)
		if err == nil || errors.Is(err, io.EOF) {
			t.Fatalf("endpoint %d exceeded its flow limit, relay returned %v", endpoint, err)
		}
	}
}

type clientLinkTestBridge struct {
	active chan struct{}
}

func (*clientLinkTestBridge) CheckClientLinkRoute(*file.Tunnel) error { return nil }

func (b *clientLinkTestBridge) RunClientLink(ctx context.Context, _ *file.Tunnel, ready func(), _ func(context.Context, net.Conn, string, string)) error {
	ready()
	close(b.active)
	<-ctx.Done()
	return ctx.Err()
}

func (b *clientLinkTestBridge) DialClientLinkTarget(context.Context, *file.Tunnel, string) (net.Conn, error) {
	return nil, errors.New("unexpected target dial")
}

func TestClientLinkListenerClosesAtExpiry(t *testing.T) {
	db := file.GetDb().JsonDb
	source := &file.Client{Id: 930001, Status: true, Flow: &file.Flow{}}
	target := &file.Client{Id: 930002, Status: true, Flow: &file.Flow{}}
	db.Clients.Store(source.Id, source)
	db.Clients.Store(target.Id, target)
	t.Cleanup(func() {
		db.Clients.Delete(source.Id)
		db.Clients.Delete(target.Id)
	})
	flow := &file.Flow{}
	bridge := &clientLinkTestBridge{active: make(chan struct{})}
	service := NewClientLinkServer(bridge, &file.Tunnel{
		Id:             930003,
		Mode:           file.ModeClientLink,
		Client:         source,
		TargetClientId: target.Id,
		TargetPort:     8080,
		ServerIp:       "127.0.0.1",
		Port:           9090,
		LinkProtocol:   common.CONN_ALL,
		Flow:           flow,
	})
	if err := service.Prepare(); err != nil {
		t.Fatal(err)
	}
	var returned atomic.Bool
	go func() {
		_ = service.Serve()
		returned.Store(true)
	}()
	t.Cleanup(func() { _ = service.Close() })
	select {
	case <-bridge.active:
	case <-time.After(3 * time.Second):
		t.Fatal("listener did not become ready")
	}
	if !service.Running() {
		t.Fatal("listener ACK did not set running status")
	}
	flow.Lock()
	flow.TimeLimit = time.Now().Add(-time.Second)
	flow.Unlock()
	deadline := time.Now().Add(3 * time.Second)
	for service.Running() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if service.Running() || returned.Load() {
		t.Fatal("expiry should release the listener while the enabled task stays scheduled")
	}
}
