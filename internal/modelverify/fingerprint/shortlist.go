// 原生 Go 0.4 短名单重排核的接入点。
//
// 上游 lm-detector SDK 0.4 把短名单重排改成纯 Go（sdk/go/rerank.go @ 10d6bf291a03424066f7e6fa6854f51d58600371，
// MIT License，Copyright (c) 2026 xqy2006；许可全文见 internal/modelverify/NOTICE.md），不再需要 WASM。
// 旧 0.3 的 rerank.wasm 文件保留在目录里作历史制品，但运行时不加载它；新检测器的 rerank_version=2
// 带 transition 特征与 transition_tau，旧检测器（缺省 rerank_version）走 v1 与 rerank_tau。
package fingerprint

import "context"

// init 把原生短名单核挂到 rank.go 的 adjustShortlist 上。该变量保持可置 nil（测试或裁剪构建），
// 此时 Analyze 走 first_pass_only 降级路径：只给首排排名、不给概率。
func init() { adjustShortlist = nativeAdjustShortlist }

// nativeAdjustShortlist 对三条完整回答运行短名单重排；不足三条或回答过短时与上游一致地原样返回。
func nativeAdjustShortlist(ctx context.Context, scores []float64, answers [][]int, det *Detector) error {
	if det == nil || len(det.Rerank) == 0 || len(answers) != 3 {
		return nil
	}
	transitions := det.RerankVersion == 2
	kernel := det.native
	if kernel == nil || kernel.transitions != transitions || len(kernel.references) != len(det.Rerank) {
		kernel = newNativeShortlist(det.Rerank, transitions)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return kernel.adjust(ctx, scores, answers)
}
