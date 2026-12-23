package model

import (
	"fmt"
	"strconv"
	"strings"
)

// SettingKeyRelayLiveFinishedRetentionSec 是管理台「实时」页保留「刚结束」请求的秒数。
//
// 只影响实时视图（进程内 RequestState 环 + SSE/快照），不碰历史日志保留天数、不写库、
// 不参与计费。终态行按服务端 finished_at + 本值过期：重连/刷新/再收到同一帧都不续期，
// 所以后端是唯一权威，前端只读负载里的 expires_at。
const SettingKeyRelayLiveFinishedRetentionSec SettingKey = "relay_live_finished_retention_seconds"

// 取值区间由用户拍板：默认 45 秒，允许 30–60 秒。上限存在的意义是实时视图只回答
// 「刚刚发生了什么」，把实时视图当历史日志用会同时顶爆进程内存与 SSE 带宽。
const (
	DefaultRelayLiveFinishedRetentionSeconds = 45
	MinRelayLiveFinishedRetentionSeconds     = 30
	MaxRelayLiveFinishedRetentionSeconds     = 60
)

// NormalizeRelayLiveFinishedRetentionSeconds 把运行期读到的值收敛到合法区间。
//
// 与 Validate 的分工：写接口用 Validate **拒绝**越界值（管理员看得见错误），
// 运行期读到一行历史/手改的脏值则夹到区间内（显示层不该因为一个坏值整个不可用），
// 读不到（老库还没种子这一行）按默认 45 秒。
func NormalizeRelayLiveFinishedRetentionSeconds(raw string) int {
	seconds, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return DefaultRelayLiveFinishedRetentionSeconds
	}
	if seconds < MinRelayLiveFinishedRetentionSeconds {
		return MinRelayLiveFinishedRetentionSeconds
	}
	if seconds > MaxRelayLiveFinishedRetentionSeconds {
		return MaxRelayLiveFinishedRetentionSeconds
	}
	return seconds
}

// ValidateRelayLiveFinishedRetention 是管理员写接口的校验：越界与非法整数一律拒绝。
func ValidateRelayLiveFinishedRetention(value string) error {
	seconds, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || seconds < MinRelayLiveFinishedRetentionSeconds || seconds > MaxRelayLiveFinishedRetentionSeconds {
		return fmt.Errorf("%s must be an integer between %d and %d",
			SettingKeyRelayLiveFinishedRetentionSec, MinRelayLiveFinishedRetentionSeconds, MaxRelayLiveFinishedRetentionSeconds)
	}
	return nil
}
