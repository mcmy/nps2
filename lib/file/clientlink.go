package file

import (
	"errors"
	"fmt"
	"net"
	"strconv"
)

const ModeClientLink = "clientlink"

var ErrClientLinkRouteCycle = errors.New("互联规则会形成转发循环，请修改监听端口或目标端口")

// GetClientLinkClients resolves the saved endpoints of a validated client link.
func (s *DbUtils) GetClientLinkClients(t *Tunnel) (source, target *Client, err error) {
	source, err = s.GetClient(t.Client.Id)
	if err != nil || source.NoStore || source.NoDisplay {
		return nil, nil, errors.New("请选择有效的源客户端")
	}
	target, err = s.GetClient(t.TargetClientId)
	if err != nil || target.NoStore || target.NoDisplay {
		return nil, nil, errors.New("请选择有效的目标客户端")
	}
	return source, target, nil
}

// ClientLinkTargetPort resolves an omitted destination each time the rule is used.
func (t *Tunnel) ClientLinkTargetPort() int {
	if t.TargetPort == 0 {
		return t.Port
	}
	return t.TargetPort
}

func (t *Tunnel) ValidateClientLink() error {
	if t.Client == nil || t.Client.Id <= 0 || t.TargetClientId <= 0 || t.TargetClientId == t.Client.Id {
		return errors.New("请选择两个不同的客户端")
	}
	if t.Port < 1 || t.Port > 65535 || t.TargetPort < 0 || t.TargetPort > 65535 {
		return errors.New("监听端口和目标端口必须在 1 到 65535 之间")
	}
	if ip := net.ParseIP(t.ServerIp); ip == nil || ip.IsMulticast() {
		return errors.New("监听地址必须为有效的本机 IP 地址")
	}
	switch t.LinkProtocol {
	case "tcp", "udp", "all":
	default:
		return errors.New("请选择 TCP、UDP 或 ALL")
	}
	if t.LinkRateLimit < 0 || int64(t.LinkRateLimit) > (1<<63-1)/1024 {
		return errors.New("无效的隧道限速")
	}
	return nil
}

// CheckClientLinkRoute checks cycles visible from saved client IDs. The bridge
// also checks live routes for clients that share a loopback network.
func (s *DbUtils) CheckClientLinkRoute(t *Tunnel) error {
	if t.Mode != ModeClientLink || t.Client == nil {
		return nil
	}
	routes := make([]ClientLinkRoute, 0)
	s.JsonDb.Tasks.Range(func(_, value any) bool {
		rule := value.(*Tunnel)
		if rule.Mode == ModeClientLink && rule.Id != t.Id && rule.Status && rule.Client != nil {
			routes = append(routes, clientLinkRouteForClientIDs(rule))
		}
		return true
	})
	return CheckClientLinkRoute(clientLinkRouteForClientIDs(t), routes)
}

func clientLinkRouteForClientIDs(t *Tunnel) ClientLinkRoute {
	return NewClientLinkRoute(t, strconv.Itoa(t.Client.Id), strconv.Itoa(t.TargetClientId))
}

type ClientLinkRoute struct {
	sourceNetwork string
	targetNetwork string
	listenerPort  int
	targetPort    int
	protocol      string
	loopback      bool
}

func NewClientLinkRoute(t *Tunnel, sourceNetwork, targetNetwork string) ClientLinkRoute {
	ip := net.ParseIP(t.ServerIp)
	return ClientLinkRoute{
		sourceNetwork: sourceNetwork,
		targetNetwork: targetNetwork,
		listenerPort:  t.Port,
		targetPort:    t.ClientLinkTargetPort(),
		protocol:      t.LinkProtocol,
		loopback:      ip.Equal(net.IPv4zero) || ip.Equal(net.IPv4(127, 0, 0, 1)),
	}
}

// CheckClientLinkRoute detects cycles in one proposed route and the supplied
// routes. The destination always dials IPv4 loopback, so IPv4 wildcard and
// 127.0.0.1 listeners can both relay that connection. TCP and UDP are separate.
func CheckClientLinkRoute(proposed ClientLinkRoute, existing []ClientLinkRoute) error {
	if !proposed.loopback {
		return nil
	}
	type endpoint struct {
		network string
		port    int
	}
	for _, protocol := range []string{"tcp", "udp"} {
		listens := func(route ClientLinkRoute) bool {
			return route.loopback && (route.protocol == "all" || route.protocol == protocol)
		}
		if !listens(proposed) {
			continue
		}
		from := func(route ClientLinkRoute) endpoint {
			return endpoint{route.sourceNetwork, route.listenerPort}
		}
		to := func(route ClientLinkRoute) endpoint {
			return endpoint{route.targetNetwork, route.targetPort}
		}
		routes := make(map[endpoint][]endpoint)
		for _, route := range existing {
			if listens(route) {
				start := from(route)
				routes[start] = append(routes[start], to(route))
			}
		}
		seen := make(map[endpoint]bool)
		start := from(proposed)
		queue := []endpoint{to(proposed)}
		for len(queue) > 0 {
			next := queue[0]
			queue = queue[1:]
			if next == start {
				return fmt.Errorf("%s %w", protocol, ErrClientLinkRouteCycle)
			}
			if !seen[next] {
				seen[next] = true
				queue = append(queue, routes[next]...)
			}
		}
	}
	return nil
}
