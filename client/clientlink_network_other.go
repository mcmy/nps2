//go:build !linux && !darwin && !windows

package client

func localClientLinkNetwork() string {
	return ""
}
