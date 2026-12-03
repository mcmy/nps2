package proxy

import (
	"bytes"
	"testing"
	"time"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/conn"
)

func TestUDPQueueBudgetAndPacketOwnership(t *testing.T) {
	e := &entry{ch: make(chan packet, 16), ctx: t.Context()}
	buf := bytes.Repeat([]byte{42}, conn.MaxFramePayload)
	e.enqueue(buf, time.Time{}, conn.MaxFramePayload)
	buf[0] = 0
	e.enqueue(buf[:1], time.Time{}, conn.MaxFramePayload)
	if len(e.ch) != 1 || e.queuedBytes.Load() != conn.MaxFramePayload {
		t.Fatalf("queued %d packets, %d bytes", len(e.ch), e.queuedBytes.Load())
	}
	if got := <-e.ch; len(got.buf) != conn.MaxFramePayload || got.buf[0] != 42 {
		t.Fatal("queued datagram changed after the receive buffer was reused")
	}
	e.queuedBytes.Store(0)
	e.enqueue(buf[:1], time.Time{}, conn.MaxFramePayload)
	if got := <-e.ch; len(got.buf) != 1 || cap(got.buf) != common.PoolSizeUdp {
		t.Fatal("small datagram retained an oversized buffer")
	}
}
