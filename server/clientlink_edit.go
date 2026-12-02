package server

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/mcmy/nps2/bridge"
	"github.com/mcmy/nps2/lib/conn"
	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/server/proxy"
)

func lockTaskLifecycle(id int) {
	taskLifecycleMu.Lock()
	waitTaskEditLocked(id)
}

func waitTaskEditLocked(id int) {
	for clientLinkEdits[id] != nil {
		done := clientLinkEdits[id]
		taskLifecycleMu.Unlock()
		<-done
		taskLifecycleMu.Lock()
	}
}

// The target always lives on the NPC. A different source client can still
// share the original listener's network namespace.
func clientLinkBindingsOverlap(old, next *file.Tunnel) bool {
	if old.Mode != file.ModeClientLink || old.Port != next.Port {
		return false
	}
	if old.LinkProtocol != "all" && next.LinkProtocol != "all" && old.LinkProtocol != next.LinkProtocol {
		return false
	}
	a, b := net.ParseIP(old.ServerIp), net.ParseIP(next.ServerIp)
	return (a.To4() == nil) == (b.To4() == nil) && (a.Equal(b) || a.IsUnspecified() || b.IsUnspecified())
}

// Called with the global lifecycle lock held. Only the task being edited is
// reserved while we wait for a remote bind, close or rollback.
func replaceEnabledClientLink(linkBridge proxy.ClientLinkBridge, old, next *file.Tunnel, current proxy.Service, reset bool) error {
	next.Status = true
	candidate := proxy.NewClientLinkServer(linkBridge, next)
	if err := candidate.Prepare(); err != nil {
		_ = candidate.Close()
		return err
	}
	done := make(chan struct{})
	clientLinkEdits[old.Id] = done
	defer func() {
		delete(clientLinkEdits, old.Id)
		close(done)
	}()
	stopped := false
	stopOld := func() error {
		taskLifecycleMu.Unlock()
		err := current.Close()
		taskLifecycleMu.Lock()
		if err != nil && !errors.Is(err, net.ErrClosed) {
			return err
		}
		RunList.CompareAndDelete(old.Id, current)
		stopped = true
		return nil
	}
	overlap := clientLinkBindingsOverlap(old, next)
	if overlap {
		if err := stopOld(); err != nil {
			_ = candidate.Close()
			return err
		}
	}
	stage := func(service *proxy.ClientLinkServer) error {
		taskLifecycleMu.Unlock()
		defer taskLifecycleMu.Lock()
		ctx, cancel := context.WithTimeout(context.Background(), conn.ClientLinkTimeout)
		defer cancel()
		return service.Stage(ctx, stopped && overlap)
	}
	err := stage(candidate)
	if !stopped && errors.Is(err, file.ErrClientLinkRouteCycle) && linkBridge.CheckClientLinkRoute(next) == nil {
		// The staged and old routes only form a cycle while they coexist.
		taskLifecycleMu.Unlock()
		_ = candidate.Close()
		taskLifecycleMu.Lock()
		if err = stopOld(); err == nil {
			candidate = proxy.NewClientLinkServer(linkBridge, next)
			err = stage(candidate)
		}
	}
	if errors.Is(err, bridge.ErrClientLinkOffline) {
		// Keep the candidate's usual retry loop for a confirmed offline node.
		err = nil
	}
	if err == nil {
		_, _, err = file.GetDb().GetClientLinkClients(next)
	}
	if err == nil && !stopped {
		err = stopOld()
		if err == nil {
			_, _, err = file.GetDb().GetClientLinkClients(next)
		}
	}
	if err == nil {
		next.NowConn = 0
		if !reset && old.Flow != nil && next.Flow != nil {
			old.Flow.RLock()
			in, out := old.Flow.InletFlow, old.Flow.ExportFlow
			old.Flow.RUnlock()
			next.Flow.Lock()
			next.Flow.InletFlow, next.Flow.ExportFlow = in, out
			next.Flow.Unlock()
		}
		err = file.GetDb().UpdateTask(next)
	}
	if err == nil {
		RunList.Store(next.Id, candidate)
		candidate.Commit()
		return nil
	}
	taskLifecycleMu.Unlock()
	_ = candidate.Close()
	taskLifecycleMu.Lock()
	if !stopped {
		return err
	}
	// The old configuration is still persisted. Its normal retry loop covers
	// a concurrent disconnect or a port acquired by another process.
	if old.Mode == file.ModeClientLink {
		restored := proxy.NewClientLinkServer(linkBridge, old)
		if restoreErr := restored.Prepare(); restoreErr != nil {
			_ = restored.Close()
			return fmt.Errorf("%w；原配置仍保留，恢复监听失败：%v", err, restoreErr)
		}
		restoreErr := stage(restored)
		RunList.Store(old.Id, restored)
		restored.Commit()
		if restoreErr != nil {
			return fmt.Errorf("%w；原配置仍保留，正在重试监听：%v", err, restoreErr)
		}
	} else if restoreErr := addTaskLocked(old); restoreErr != nil {
		return fmt.Errorf("%w；恢复原监听失败：%v", err, restoreErr)
	}
	return err
}
