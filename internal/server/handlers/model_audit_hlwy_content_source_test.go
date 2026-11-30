package handlers

import (
	"context"
	"testing"

	"github.com/zhizhishu/octopus/internal/modelverify"
	"github.com/zhizhishu/octopus/internal/op"
)

// hlwy 问的是「1..355 取第一个整数」，参考项目（hlwy-ai-checker）只读正文。
// 若正文为空、Content 是从 reasoning_content 回落的，那串数字来自思维链，
// 不是一次取值——必须算无效样本，绝不能进 raw_numbers 污染分布。
func TestHlwySampleOnceRejectsReasoningFallback(t *testing.T) {
	newSender := func(fromReasoning bool) *hlwyFakeSender {
		return &hlwyFakeSender{ask: func(context.Context, modelverify.Ask) (modelverify.Response, error) {
			return modelverify.Response{
				Content:              "217",
				ContentFromReasoning: fromReasoning,
				FinishReason:         "length",
				Usage:                modelverify.Usage{Input: 11, Completion: 7},
			}, nil
		}}
	}

	outcome, fatal, usageInput, usageCompletion := hlwySampleOnce(context.Background(), newSender(true), 0, 0, 0)
	if outcome.Result != op.HlwySlotInvalid {
		t.Fatalf("result = %q, want invalid（思维链回落的正文不算一次取值）", outcome.Result)
	}
	if outcome.Number != 0 || outcome.StrictInteger {
		t.Fatalf("无效样本不该产出数字，number=%d strict=%v", outcome.Number, outcome.StrictInteger)
	}
	if !outcome.Truncated {
		t.Fatal("finish_reason=length 仍必须记为截断证据")
	}
	if fatal != "" {
		t.Fatalf("停轮原因 = %q, want empty（无效回答不是上游拒收）", fatal)
	}
	// 用量照常返回：无效样本也是观测。
	if usageInput != 11 || usageCompletion != 7 {
		t.Fatalf("usage = %d/%d, want 11/7", usageInput, usageCompletion)
	}

	// 同一条回答，只是不来自思维链 → 正常采信，证明判定确实由来源标记驱动。
	valid, validFatal, _, _ := hlwySampleOnce(context.Background(), newSender(false), 0, 0, 0)
	if valid.Result != op.HlwySlotValid || valid.Number != 217 || !valid.StrictInteger {
		t.Fatalf("正文直接给出的 217 应采信，outcome=%+v", valid)
	}
	if validFatal != "" {
		t.Fatalf("停轮原因 = %q, want empty", validFatal)
	}
}
