package connection

import (
	"errors"
	"slices"
)

func validateSharedRoutes(routes []muxRoute, managerHTTPS bool) error {
	if len(routes) < 2 {
		return nil
	}
	if managerHTTPS && slices.Contains(routes, webRoute) {
		return errors.New("management HTTPS (web_open_ssl=true) cannot share a TCP listener with other routes; configure a separate web_ip or web_port")
	}
	if slices.Contains(routes, bridgeWSSRoute) {
		switch {
		case slices.Contains(routes, bridgeTLSRoute):
			return errors.New("WSS bridge (bridge_wss_port) cannot share a TCP listener with the raw TLS bridge (bridge_tls_port); use separate TCP bindings")
		case slices.Contains(routes, httpsRoute):
			return errors.New("WSS bridge (bridge_wss_port) cannot share a TCP listener with the HTTPS proxy (https_proxy_port); use separate TCP bindings")
		}
	}
	return nil
}
