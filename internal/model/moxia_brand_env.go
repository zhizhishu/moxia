package model

import (
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/conf"
)

// 部署期环境变量只做**初值**的五个设置补贴（方案 B 车道 B 移出 setting.go）。
//
// 规则与改名前一致：环境变量只种子 DefaultSettings 的初始值，一旦该行落库，
// 设置页/数据库里的值优先，环境变量不再影响运行。读法统一走 conf.Env(suffix)：
// MOXIA_<SUFFIX> 优先，旧名 OCTOPUS_<SUFFIX> 兜底，显式空值以空串为准。
//
// 移到这里是为了不给 model/setting.go 的既有行数上限加码：这些函数一个字没改，
// 仍然属于 settings 默认值口径，只是换个文件放。

// defaultUpstreamHeaderTimeoutSeconds mirrors the historical behaviour: the deploy-time
// environment only seeds the initial value, the stored row wins afterwards.
func defaultUpstreamHeaderTimeoutSeconds() string {
	raw := strings.TrimSpace(conf.Env("UPSTREAM_HEADER_TIMEOUT_SECONDS"))
	if raw == "" {
		return "0"
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return "0"
	}
	if value < 0 {
		return "0"
	}
	if value > MaxUpstreamHeaderTimeoutSeconds {
		return strconv.Itoa(MaxUpstreamHeaderTimeoutSeconds)
	}
	return strconv.Itoa(value)
}

// defaultRelayRequestTotalTimeoutSeconds mirrors defaultUpstreamHeaderTimeoutSeconds:
// the environment may only seed the initial value, the stored row wins afterwards.
func defaultRelayRequestTotalTimeoutSeconds() string {
	raw := strings.TrimSpace(conf.Env("RELAY_REQUEST_TOTAL_TIMEOUT_SECONDS"))
	if raw == "" {
		return DefaultRelayRequestTotalTimeoutSeconds
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return DefaultRelayRequestTotalTimeoutSeconds
	}
	if value > MaxRelayRequestTotalTimeoutSeconds {
		value = MaxRelayRequestTotalTimeoutSeconds
	}
	return strconv.Itoa(value)
}

func defaultRelayStreamKeepaliveIntervalSeconds() string {
	raw := strings.TrimSpace(conf.Env("RELAY_STREAM_KEEPALIVE_INTERVAL_SECONDS"))
	if raw == "" {
		return "15"
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return "15"
	}
	if value < 0 {
		return "0"
	}
	return strconv.Itoa(value)
}

func defaultFirstByteKeepaliveDelaySeconds() string {
	raw := strings.TrimSpace(conf.Env("RELAY_FIRST_BYTE_KEEPALIVE_DELAY_SECONDS"))
	if raw == "" {
		return "20"
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return "20"
	}
	if value < 0 {
		return "20"
	}
	return strconv.Itoa(value)
}

func defaultRelayStreamDataIntervalTimeoutSeconds() string {
	raw := strings.TrimSpace(conf.Env("RELAY_STREAM_DATA_INTERVAL_TIMEOUT_SECONDS"))
	if raw == "" {
		return DefaultRelayStreamDataIntervalTimeoutSeconds
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return DefaultRelayStreamDataIntervalTimeoutSeconds
	}
	if value < 0 {
		return "0"
	}
	return strconv.Itoa(value)
}
