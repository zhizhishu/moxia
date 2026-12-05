package conf

// 部署期环境变量只有一个读法（Moxia 化，方案 B 车道 A）。
//
// 每个开关只有一个逻辑名（suffix），也只认一个完整键：MOXIA_<SUFFIX>。改名前的
// OCTOPUS_<SUFFIX> 已经彻底退出——它不再被读、不再当兜底、也不再打弃用提示：
// 旧变量留在环境里就是「没配置」，不会悄悄改变运行行为。调用方只传 suffix、
// 不许自己拼前缀——拼前缀的地方一多，「主名 / 空值」两件事迟早各地一套语义。
//
// 两条硬规矩：
//
//  1. MOXIA_<SUFFIX> 只要**出现**（哪怕值是空串）就以它为准。空串是运维明确说了
//     「不要这个值」，不等于「没配置」：把 MOXIA_ADMIN_TOKEN= 当成「未配置」去猜
//     别的键，等于让一把本该停用的旧令牌继续生效。
//  2. 本文件不依赖 log / model / 任何上层包，也不做包级初始化碰日志：relay 的包级
//     init（SSE 事件上限）和 update 的包级变量（GitHub token）都从这里读，那时候
//     日志器还没就绪。

import (
	"os"
	"strings"
)

// envKey 把 suffix 规范化成一个完整键名。suffix 为空（或只有空白、下划线）时返回
// ok=false——拼不出键就不猜，直接当未设置。
func envKey(suffix string) (string, bool) {
	suffix = strings.ToUpper(strings.Trim(strings.TrimSpace(suffix), "_"))
	if suffix == "" {
		return "", false
	}
	return strings.ToUpper(APP_NAME) + "_" + suffix, true
}

// Env 返回 suffix 对应的部署期值：只读 MOXIA_<SUFFIX>，没设置返回空串。
// 只传 suffix，不要传完整变量名。
func Env(suffix string) string {
	value, _ := LookupEnv(suffix)
	return value
}

// EnvOr 与 Env 相同，但没配置时返回 fallback。MOXIA_<SUFFIX> 只要**出现**（含空串）
// 就原样返回：显式设成空是「不要这个值」，不能让 fallback 顶上去。
func EnvOr(suffix, fallback string) string {
	if value, ok := LookupEnv(suffix); ok {
		return value
	}
	return fallback
}

// LookupEnv 与 Env 相同，但把「到底有没有配置」一起返回，供区分「显式设成空」与
// 「压根没设」的调用方使用（例如运行日志级别）。MOXIA_<SUFFIX> 出现（含空串）即
// 为 true；没出现才是 false。
func LookupEnv(suffix string) (string, bool) {
	key, ok := envKey(suffix)
	if !ok {
		return "", false
	}
	if value, present := os.LookupEnv(key); present {
		return value, true
	}
	return "", false
}
