package requestaudit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

// openai_moderation_multi.go — 多图审查：一张图一次 /v1/moderations 调用。
//
// 为什么：omni-moderation-latest 一次只收 1 张图，2 张以上必回 HTTP 400
// too_many_images；旧实现把全部图塞进同一个请求，于是多图请求永远被记成
// 「此方法未审」。参照 new-api-learning/plugins/tasks/content-moderation/plugin.js:318-378
// （图片一张一请求、另有张数上限）。sub2api-learning/backend/internal/service/content_moderation.go:1155-1165
// 的「多图不得复用放行缓存、不得把不同图的结论合并成一条」在此同样成立：本方法的
// 只有纯文本可缓存。多图保证三件事：每批独立调用、失败逐图
// 留痕、部分成功绝不冒充全部通过。

// maxModerationImagesPerRequest 一次业务请求最多审 4 张图：够多屏截图用，也不至于把
// 渠道 RPM 一次烧光（超出的图在 extractModerationInput 里截断并记未审原因）。
const maxModerationImagesPerRequest = 4

// uncoveredImagesOverLimit 图数超上限的未审原因（提取阶段写进 ModerationInput）。
const uncoveredImagesOverLimit = "images exceed 4 limit (first 4 audited)"

// moderateInput 是 OpenAI 阶段的入口。0/1 张图原样走单次调用（不多加超时/协程/拷贝，
// 单图与纯文本行为的唯一路径）；2 张以上按「一张一请求」拆批并发，共享一个 3 秒预算。
// called 口径与单次调用一致：真发出过请求（含 429/超时/上游错误）就算。
func (a *Auditor) moderateInput(ctx context.Context, oc *OpenAIConfig, input *ModerationInput, escalate bool) (*ModerationResult, moderationAccounting, error) {
	if len(input.Images) <= 1 {
		result, called, err := a.callModeration(ctx, oc, *input)
		var accounting moderationAccounting
		accounting.record(called, result)
		return result, accounting, err
	}
	// 文本只跟第一张图走一遍：重复文本等于重复判定，其余批次只带各自那张图。
	count := min(len(input.Images), maxModerationImagesPerRequest)
	batches := make([]ModerationInput, count)
	batches[0] = ModerationInput{Text: input.Text, Images: []string{input.Images[0]}}
	for i := 1; i < count; i++ {
		batches[i] = ModerationInput{Images: []string{input.Images[i]}}
	}
	// 共享预算：所有批次共用一个 3 秒窗口，不能按批各给 3 秒（那会把一次业务请求的
	// 最坏时延乘上批数）。生产里每个批次各自走 ChannelResolver 的闸门/RPM 记账。
	ctx, cancel := context.WithTimeout(ctx, OpenAIModerationTimeout)
	defer cancel()
	results := make([]*ModerationResult, count)
	called := make([]bool, count)
	errs := make([]error, count)
	var wg sync.WaitGroup
	stopped := errors.New("moderation blocked")
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	for i := range batches {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			result, wasCalled, err := a.callModeration(ctx, oc, batches[i])
			if errors.Is(err, context.Canceled) && context.Cause(ctx) == stopped {
				err = stopped
			}
			results[i], called[i], errs[i] = result, wasCalled, err
			if !moderationBatchSucceeded(result, err) {
				return
			}
			if hits, _ := evaluateStage(oc, result, escalate); len(hits) == 0 || oc.Mode == ModeObserve {
				return
			}
			// 早期短路：这一批已命中阈值，剩下的批次不必再花预算/额度。
			stop(stopped)
		}(i)
	}
	wg.Wait() // 所有协程必须先结束：返回后不得再有 goroutine 碰到 result/input

	merged := &ModerationResult{Categories: map[string]bool{}, CategoryScores: map[string]float64{}}
	var accounting moderationAccounting
	for i := range batches {
		accounting.record(called[i], results[i])
	}
	settled := 0
	var firstErr error
	for i := range batches {
		if !moderationBatchSucceeded(results[i], errs[i]) {
			if firstErr == nil {
				firstErr = moderationBatchError(errs[i])
			}
			continue
		}
		settled++
		var missing []string
		for category := range oc.CategoryThresholds {
			if _, ok := results[i].CategoryScores[category]; !ok {
				missing = append(missing, category)
			}
		}
		if len(missing) > 0 {
			slices.Sort(missing)
			input.Uncovered = append(input.Uncovered, fmt.Sprintf("image %d uncovered categories: %s", i+1, strings.Join(missing, ",")))
		}
		// 合并口径：类别取逻辑或、分数取逐键最大、Flagged 任一为真。一律写进新分配的
		// map，绝不改动调用方（mock/上游）给的 map。
		for category, flagged := range results[i].Categories {
			merged.Categories[category] = merged.Categories[category] || flagged
		}
		for category, score := range results[i].CategoryScores {
			if existing, ok := merged.CategoryScores[category]; !ok || score > existing {
				merged.CategoryScores[category] = score
			}
		}
		if results[i].Flagged {
			merged.Flagged = true
		}
	}
	if settled == 0 {
		// 一批都没审成：整段按错误上报（调用方记「此方法未审」），不假装通过。
		return nil, accounting, fmt.Errorf("all %d image batches failed: %v", count, firstErr)
	}
	// 仅略过命中后主动取消的批次，独立失败仍需记录。
	for i := range batches {
		if moderationBatchSucceeded(results[i], errs[i]) || errors.Is(errs[i], stopped) {
			continue
		}
		reason := fmt.Sprintf("image %d not audited: %v", i+1, moderationBatchError(errs[i]))
		if i == 0 && strings.TrimSpace(input.Text) != "" {
			// 批次 0 还带着文本：说清楚文本也没审到。
			reason = "text and " + reason
		}
		if !slices.Contains(input.Uncovered, reason) {
			input.Uncovered = append(input.Uncovered, reason)
		}
	}
	return merged, accounting, nil
}

// moderationBatchSucceeded 一批算「审成了」的条件：没有错误、有结果、且结果里有类别
// 或分数。nil/空结果配 nil 错误等于没审（与单次调用的「empty moderation result」同口径）。
func moderationBatchSucceeded(result *ModerationResult, err error) bool {
	return err == nil && result != nil && (len(result.Categories) > 0 || len(result.CategoryScores) > 0)
}

// moderationBatchError 把一批「没审成」的原因说成一句：上游错误原样保留，nil 错误但
// 空结果按空结果记。
func moderationBatchError(err error) error {
	if err != nil {
		return err
	}
	return errors.New("empty moderation result")
}
