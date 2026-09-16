package common

import (
	"fmt"
	"strconv"
	"strings"
)

type TunnelPortMapping struct {
	ServerPort int
	Target     string
}

// MaxTunnelPortMappings bounds the amount of listeners one persisted tunnel
// may create. Keep this limit in the parser so every caller, including tasks
// restored from disk, receives the same protection.
const MaxTunnelPortMappings = 256

type portSegment struct {
	start   int
	end     int
	isRange bool
}

// ParseTunnelPortMappings expands a TCP/UDP port mapping while preserving
// comma-separated segment order. Single ports map to single ports and ranges
// map to ranges containing the same number of ports.
func ParseTunnelPortMappings(serverSpec, targetSpec string) ([]TunnelPortMapping, error) {
	serverSegments, err := parseMappingPortSegments(serverSpec, "服务端口")
	if err != nil {
		return nil, err
	}

	targetHost, targetPortSpec, err := splitRangeTarget(targetSpec)
	if err != nil {
		return nil, err
	}
	targetSegments, err := parseMappingPortSegments(targetPortSpec, "目标端口")
	if err != nil {
		return nil, err
	}
	if len(serverSegments) != len(targetSegments) {
		return nil, fmt.Errorf("服务端口与目标端口的分段数量必须一致")
	}

	seen := make(map[int]struct{})
	mappings := make([]TunnelPortMapping, 0)
	totalMappings := 0
	for i := range serverSegments {
		serverSegment := serverSegments[i]
		targetSegment := targetSegments[i]
		if serverSegment.isRange != targetSegment.isRange {
			return nil, fmt.Errorf("第 %d 段必须单端口对应单端口、范围对应范围", i+1)
		}
		serverCount := serverSegment.end - serverSegment.start + 1
		targetCount := targetSegment.end - targetSegment.start + 1
		if serverCount != targetCount {
			return nil, fmt.Errorf("第 %d 段的服务端口与目标端口数量不一致", i+1)
		}
		totalMappings += serverCount
		if totalMappings > MaxTunnelPortMappings {
			return nil, fmt.Errorf("单条隧道最多映射 %d 个端口", MaxTunnelPortMappings)
		}

		for offset := 0; offset < serverCount; offset++ {
			serverPort := serverSegment.start + offset
			if _, ok := seen[serverPort]; ok {
				return nil, fmt.Errorf("服务端口 %d 重复", serverPort)
			}
			seen[serverPort] = struct{}{}

			targetPort := strconv.Itoa(targetSegment.start + offset)
			if targetHost != "" {
				targetPort = targetHost + ":" + targetPort
			}
			mappings = append(mappings, TunnelPortMapping{ServerPort: serverPort, Target: targetPort})
		}
	}
	return mappings, nil
}

func parseMappingPortSegments(spec, field string) ([]portSegment, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, fmt.Errorf("%s不能为空", field)
	}
	if strings.Count(spec, ",")+1 > MaxTunnelPortMappings {
		return nil, fmt.Errorf("单条隧道最多映射 %d 个端口", MaxTunnelPortMappings)
	}

	rawSegments := strings.Split(spec, ",")
	segments := make([]portSegment, 0, len(rawSegments))
	for i, raw := range rawSegments {
		value := strings.TrimSpace(raw)
		if value == "" {
			return nil, fmt.Errorf("%s第 %d 段为空", field, i+1)
		}

		parts := strings.Split(value, "-")
		if len(parts) > 2 {
			return nil, fmt.Errorf("%s第 %d 段格式无效", field, i+1)
		}
		start, err := parseMappingPort(parts[0])
		if err != nil {
			return nil, fmt.Errorf("%s第 %d 段无效: %w", field, i+1, err)
		}
		segment := portSegment{start: start, end: start}
		if len(parts) == 2 {
			end, err := parseMappingPort(parts[1])
			if err != nil {
				return nil, fmt.Errorf("%s第 %d 段无效: %w", field, i+1, err)
			}
			if end < start {
				return nil, fmt.Errorf("%s第 %d 段的范围起始端口不能大于结束端口", field, i+1)
			}
			segment.end = end
			segment.isRange = true
		}
		segments = append(segments, segment)
	}
	return segments, nil
}

func parseMappingPort(value string) (int, error) {
	value = strings.TrimSpace(value)
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("端口 %q 必须是 1-65535 的整数", value)
	}
	return port, nil
}

func splitRangeTarget(targetSpec string) (host, portSpec string, err error) {
	targetSpec = strings.TrimSpace(strings.ReplaceAll(targetSpec, "\r\n", "\n"))
	if targetSpec == "" {
		return "", "", fmt.Errorf("目标地址不能为空")
	}
	if strings.ContainsAny(targetSpec, "\r\n") {
		return "", "", fmt.Errorf("范围映射的目标地址必须使用逗号分隔，不能包含换行")
	}

	firstComma := strings.IndexByte(targetSpec, ',')
	firstSegment := targetSpec
	remaining := ""
	if firstComma >= 0 {
		firstSegment = targetSpec[:firstComma]
		remaining = targetSpec[firstComma:]
	}
	if _, parseErr := parseMappingPortSegments(firstSegment, "目标端口"); parseErr == nil {
		return "", targetSpec, nil
	}

	separator := strings.LastIndex(firstSegment, ":")
	if separator <= 0 || separator == len(firstSegment)-1 {
		return "", "", fmt.Errorf("目标地址格式无效")
	}
	host = strings.TrimSpace(firstSegment[:separator])
	firstPort := strings.TrimSpace(firstSegment[separator+1:])
	if host == "" {
		return "", "", fmt.Errorf("目标主机不能为空")
	}
	if strings.ContainsAny(host, "\r\n,") {
		return "", "", fmt.Errorf("目标主机格式无效")
	}
	return host, firstPort + remaining, nil
}
