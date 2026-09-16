package common

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestParseTunnelPortMappingsSupportedTargets(t *testing.T) {
	tests := []struct {
		name       string
		targetSpec string
		want       []TunnelPortMapping
	}{
		{name: "host and matching ports", targetSpec: "127.0.0.1:80,443,8080-8089,9000", want: expectedMappings("127.0.0.1", []int{80, 443, 8080, 8081, 8082, 8083, 8084, 8085, 8086, 8087, 8088, 8089, 9000})},
		{name: "local matching ports", targetSpec: "80,443,8080-8089,9000", want: expectedMappings("", []int{80, 443, 8080, 8081, 8082, 8083, 8084, 8085, 8086, 8087, 8088, 8089, 9000})},
		{name: "local shifted range", targetSpec: "80,443,8090-8099,9000", want: expectedMappings("", []int{80, 443, 8090, 8091, 8092, 8093, 8094, 8095, 8096, 8097, 8098, 8099, 9000})},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseTunnelPortMappings("80,443,8080-8089,9000", tt.targetSpec)
			if err != nil {
				t.Fatalf("ParseTunnelPortMappings() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ParseTunnelPortMappings() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestParseTunnelPortMappingsRejectsNonMatchingSegments(t *testing.T) {
	tests := []struct {
		name, serverSpec, targetSpec, wantError string
	}{
		{name: "segment count", serverSpec: "80,443", targetSpec: "80", wantError: "分段数量"},
		{name: "single to range", serverSpec: "80,443", targetSpec: "80-80,443", wantError: "单端口对应单端口"},
		{name: "range size", serverSpec: "8080-8089", targetSpec: "9080-9088", wantError: "数量不一致"},
		{name: "duplicate server port", serverSpec: "80,80", targetSpec: "80,81", wantError: "重复"},
		{name: "descending range", serverSpec: "8089-8080", targetSpec: "9080-9089", wantError: "起始端口"},
		{name: "out of range", serverSpec: "65536-65537", targetSpec: "80-81", wantError: "1-65535"},
		{name: "target newline", serverSpec: "80,81", targetSpec: "80\n81", wantError: "不能包含换行"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseTunnelPortMappings(tt.serverSpec, tt.targetSpec)
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("ParseTunnelPortMappings() error = %v, want substring %q", err, tt.wantError)
			}
		})
	}
}

func TestParseTunnelPortMappingsSupportsBracketedIPv6(t *testing.T) {
	got, err := ParseTunnelPortMappings("8000-8001", "[::1]:9000-9001")
	if err != nil {
		t.Fatalf("ParseTunnelPortMappings() error = %v", err)
	}
	want := []TunnelPortMapping{{ServerPort: 8000, Target: "[::1]:9000"}, {ServerPort: 8001, Target: "[::1]:9001"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseTunnelPortMappings() = %#v, want %#v", got, want)
	}
}

func TestParseTunnelPortMappingsRejectsTooManyPorts(t *testing.T) {
	serverSpec := "1-" + strconv.Itoa(MaxTunnelPortMappings+1)
	targetSpec := "1001-" + strconv.Itoa(1001+MaxTunnelPortMappings)
	_, err := ParseTunnelPortMappings(serverSpec, targetSpec)
	if err == nil || !strings.Contains(err.Error(), "最多映射") {
		t.Fatalf("ParseTunnelPortMappings() error = %v, want mapping limit error", err)
	}
}

func TestParseTunnelPortMappingsAcceptsMaximumPorts(t *testing.T) {
	serverSpec := "1-" + strconv.Itoa(MaxTunnelPortMappings)
	targetSpec := "1001-" + strconv.Itoa(1000+MaxTunnelPortMappings)
	mappings, err := ParseTunnelPortMappings(serverSpec, targetSpec)
	if err != nil {
		t.Fatalf("ParseTunnelPortMappings() error = %v", err)
	}
	if len(mappings) != MaxTunnelPortMappings {
		t.Fatalf("got %d mappings, want %d", len(mappings), MaxTunnelPortMappings)
	}
}

func expectedMappings(host string, targetPorts []int) []TunnelPortMapping {
	serverPorts := []int{80, 443, 8080, 8081, 8082, 8083, 8084, 8085, 8086, 8087, 8088, 8089, 9000}
	mappings := make([]TunnelPortMapping, len(serverPorts))
	for i := range serverPorts {
		target := strconv.Itoa(targetPorts[i])
		if host != "" {
			target = host + ":" + target
		}
		mappings[i] = TunnelPortMapping{ServerPort: serverPorts[i], Target: target}
	}
	return mappings
}
