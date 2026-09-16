package proxy

import (
	"errors"
	"net"
	"sync"

	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/file"
)

// PortRangeService owns all listeners belonging to one persisted tunnel row.
// Child tasks share the parent flow and rate limiters, so the UI can treat the
// mapping as one service while each listener uses its paired target.
type PortRangeService struct {
	services    []Service
	lifecycleMu sync.Mutex
	prepared    bool
	closed      bool
}

func NewPortRangeService(bridge NetBridge, task *file.Tunnel, mappings []common.TunnelPortMapping, allowLocalProxy bool) *PortRangeService {
	service := &PortRangeService{services: make([]Service, 0, len(mappings))}
	for _, mapping := range mappings {
		child := rangeChildTask(task, mapping)
		if child.Mode == "udp" {
			service.services = append(service.services, NewUdpModeServer(bridge, child, allowLocalProxy))
		} else {
			service.services = append(service.services, NewTunnelModeServer(ProcessTunnel, bridge, child, allowLocalProxy))
		}
	}
	return service
}

func (s *PortRangeService) Start() error {
	if err := s.Prepare(); err != nil {
		return err
	}
	return s.Serve()
}

func (s *PortRangeService) Prepare() error {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if s.closed {
		return net.ErrClosed
	}
	if s.prepared {
		return nil
	}
	if len(s.services) == 0 {
		return errors.New("port range has no listeners")
	}
	for _, child := range s.services {
		var err error
		switch service := child.(type) {
		case *TunnelModeServer:
			err = service.Prepare()
		case *UdpModeServer:
			err = service.Prepare()
		default:
			err = errors.New("unsupported port range service")
		}
		if err != nil {
			for _, opened := range s.services {
				_ = opened.Close()
			}
			s.closed = true
			return err
		}
	}
	s.prepared = true
	return nil
}

func (s *PortRangeService) Serve() error {
	s.lifecycleMu.Lock()
	prepared := s.prepared
	closed := s.closed
	s.lifecycleMu.Unlock()
	if closed || !prepared {
		return net.ErrClosed
	}
	errCh := make(chan error, len(s.services))
	for _, child := range s.services {
		go func(service Service) {
			switch child := service.(type) {
			case *TunnelModeServer:
				errCh <- child.Serve()
			case *UdpModeServer:
				errCh <- child.Serve()
			default:
				errCh <- errors.New("unsupported port range service")
			}
		}(child)
	}
	err := <-errCh
	_ = s.Close()
	return err
}

func (s *PortRangeService) Close() error {
	s.lifecycleMu.Lock()
	if s.closed {
		s.lifecycleMu.Unlock()
		return nil
	}
	s.closed = true
	s.lifecycleMu.Unlock()
	var closeErr error
	for _, service := range s.services {
		closeErr = errors.Join(closeErr, service.Close())
	}
	return closeErr
}

func rangeChildTask(parent *file.Tunnel, mapping common.TunnelPortMapping) *file.Tunnel {
	return &file.Tunnel{
		Id:           parent.Id,
		Port:         mapping.ServerPort,
		ServerIp:     parent.ServerIp,
		Mode:         parent.Mode,
		Status:       parent.Status,
		Client:       parent.Client,
		Ports:        parent.Ports,
		Flow:         parent.Flow,
		RateLimit:    parent.RateLimit,
		RateIn:       parent.RateIn,
		RateOut:      parent.RateOut,
		Password:     parent.Password,
		Remark:       parent.Remark,
		TargetAddr:   parent.TargetAddr,
		TargetType:   parent.TargetType,
		DestAclMode:  parent.DestAclMode,
		DestAclRules: parent.DestAclRules,
		DestAclSet:   parent.DestAclSet,
		NoStore:      parent.NoStore,
		IsHttp:       parent.IsHttp,
		HttpProxy:    parent.HttpProxy,
		Socks5Proxy:  parent.Socks5Proxy,
		LocalPath:    parent.LocalPath,
		StripPre:     parent.StripPre,
		ReadOnly:     parent.ReadOnly,
		RangeParent:  parent,
		Target: &file.Target{
			TargetStr:     mapping.Target,
			LocalProxy:    parent.Target.LocalProxy,
			ProxyProtocol: parent.Target.ProxyProtocol,
		},
		UserAuth:     parent.UserAuth,
		MultiAccount: parent.MultiAccount,
	}
}
