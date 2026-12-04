package conf

// 部署期环境变量只有一个读法（Moxia 化，方案 B 车道 A）。
//
// 每个开关只有一个逻辑名（suffix），读取顺序固定：先看 MOXIA_<SUFFIX>，没有再落到旧名
// OCTOPUS_<SUFFIX>。调用方只传 suffix、不许自己拼前缀——拼前缀的地方一多，
// 「主名 / 旧名 / 空值」三件事迟早各地一套语义。
//
// 三条硬规矩：
//
//  1. MOXIA_<SUFFIX> 只要**出现**（哪怕值是空串）就以它为准，绝不回落到旧名。
//     空串是运维明确说了「不要这个值」，不等于「没配置」。秘密类尤其致命：
//     把 MOXIA_ADMIN_TOKEN= 当成「未配置」去复活 OCTOPUS_ADMIN_TOKEN，等于让一把
//     本该停用的旧令牌继续生效。
//  2. 回落到旧名时每个旧键只提示一次，提示里只有键名，永远不打值（值可能是秘密）。
//  3. 本文件不依赖 log / model / 任何上层包，也不做包级初始化碰日志：relay 的包级
//     init（SSE 事件上限）和 update 的包级变量（GitHub token）都从这里读，那时候
//     日志器还没就绪，写 stderr 最稳，也没有 import 环的风险。

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// envDeprecationOut 是旧键弃用提示的出口（测试替换它；生产是 stderr）。
var envDeprecationOut io.Writer = os.Stderr

// envLegacyWarned 记录已经提示过的旧键，保证每个旧键只提示一次。
var envLegacyWarned sync.Map

// envKeys 把 suffix 规范化成主名 / 旧名两个完整键。suffix 为空（或只有空白、下划线）
// 时返回 ok=false——拼不出键就不猜，直接当未设置。
func envKeys(suffix string) (primary, legacy string, ok bool) {
	suffix = strings.ToUpper(strings.Trim(strings.TrimSpace(suffix), "_"))
	if suffix == "" {
		return "", "", false
	}
	return strings.ToUpper(APP_NAME) + "_" + suffix, strings.ToUpper(LEGACY_APP_NAME) + "_" + suffix, true
}

// Env 返回 suffix 对应的部署期值：MOXIA_<SUFFIX> 优先，旧名 OCTOPUS_<SUFFIX> 兜底，
// 两边都没有返回空串。只传 suffix，不要传完整变量名。
func Env(suffix string) string {
	value, _ := LookupEnv(suffix)
	return value
}

// LookupEnv 与 Env 相同，但把「到底有没有配置」一起返回，供区分「显式设成空」与
// 「压根没设」的调用方使用（例如运行日志级别）。MOXIA_<SUFFIX> 出现（含空串）即
// 为 true；只有回落到旧名时也是 true；两边都没出现才是 false。
func LookupEnv(suffix string) (string, bool) {
	primary, legacy, ok := envKeys(suffix)
	if !ok {
		return "", false
	}
	if value, present := os.LookupEnv(primary); present {
		return value, true
	}
	if value, present := os.LookupEnv(legacy); present {
		warnLegacyEnv(primary, legacy)
		return value, true
	}
	return "", false
}

// warnLegacyEnv 提示一次旧键已弃用：只写键名，不写值。
func warnLegacyEnv(primary, legacy string) {
	out := envDeprecationOut
	if out == nil {
		return
	}
	if _, loaded := envLegacyWarned.LoadOrStore(legacy, struct{}{}); loaded {
		return
	}
	fmt.Fprintf(out, "%s: environment variable %s is deprecated, use %s instead\n", BRAND_NAME, legacy, primary)
}
