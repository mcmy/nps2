package server

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/server/proxy"
)

type editBindBridge struct {
	started chan struct{}
	release chan struct{}
}

func (*editBindBridge) CheckClientLinkRoute(*file.Tunnel) error { return nil }

func (b *editBindBridge) RunClientLink(ctx context.Context, _ *file.Tunnel, _ func(), _ func(context.Context, net.Conn, string, string)) error {
	select {
	case b.started <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-b.release:
		return conn.ErrClientLinkPortInUse
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (*editBindBridge) DialClientLinkTarget(context.Context, *file.Tunnel, string) (net.Conn, error) {
	return nil, errors.New("unexpected target dial")
}

func TestClientLinkFailedEditLeavesOriginalAndDoesNotBlockOtherTasks(t *testing.T) {
	db := file.GetDb().JsonDb
	old := testTCPTask(921001, 8111)
	old.Mode, old.LinkProtocol = file.ModeClientLink, "tcp"
	old.Client = &file.Client{Id: 921002, Status: true, Flow: &file.Flow{}}
	target := &file.Client{Id: 921003, Status: true, Flow: &file.Flow{}}
	old.TargetClientId, old.TargetPort = target.Id, 8333
	db.Clients.Store(old.Client.Id, old.Client)
	db.Clients.Store(target.Id, target)
	db.Tasks.Store(old.Id, old)
	defer db.Clients.Delete(old.Client.Id)
	defer db.Clients.Delete(target.Id)
	defer db.Tasks.Delete(old.Id)

	b := &editBindBridge{started: make(chan struct{}, 1), release: make(chan struct{})}
	original := proxy.NewClientLinkServer(b, old)
	RunList.Store(old.Id, original)
	defer RunList.Delete(old.Id)
	defer original.Close()
	next := old.Clone()
	next.Port++
	result := make(chan error, 1)
	go func() {
		lockTaskLifecycle(old.Id)
		defer taskLifecycleMu.Unlock()
		result <- replaceEnabledClientLink(b, old, next, original, false)
	}()
	select {
	case <-b.started:
	case <-time.After(2 * time.Second):
		t.Fatal("edit never requested a bind")
	}
	unrelated := make(chan error, 1)
	go func() { unrelated <- StartTask(921004) }()
	select {
	case <-unrelated: // A missing unrelated task is resolved immediately.
	case <-time.After(2 * time.Second):
		close(b.release)
		t.Fatal("remote bind held the global lifecycle lock")
	}
	queued := make(chan struct{})
	go func() {
		lockTaskLifecycle(old.Id)
		taskLifecycleMu.Unlock()
		close(queued)
	}()
	select {
	case <-queued:
		t.Fatal("concurrent operation on the same rule bypassed its edit")
	case <-time.After(20 * time.Millisecond):
	}
	close(b.release)
	if err := <-result; !errors.Is(err, conn.ErrClientLinkPortInUse) {
		t.Fatalf("edit result = %v", err)
	}
	<-queued
	if runtime, _ := RunList.Load(old.Id); runtime != original {
		t.Fatal("failed candidate replaced the original service")
	}
	if saved, _ := db.Tasks.Load(old.Id); saved != old {
		t.Fatal("failed candidate replaced the original configuration")
	}
}
