package op

import (
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// 首字 P90 与吞吐中位数的边界契约（Track 1，2026-12）。
//
// 经由 relayLogFirstTokenSample 统一闸门：
//   - 失败行（含仅带 error_code / error_status 的失败行）不进首字样本；
//   - 0 / 负数 Ftut 及 Ftut > UseTime 的异常倒挂行不进首字样本；
//   - 没有有效样本时 FirstTokenP90Ms 就是 0 哨兵（由 UI 翻成 -- / —），不会编出 0.00s；
//   - 吞吐中位数的样本数与之**互相独立**：一行可以贡献首字样本却不贡献吞吐样本。
func TestModelHealthFirstTokenP90Boundaries(t *testing.T) {
	ctx := setupRelayLogTest(t)

	now := time.Now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	at := func(minutes int) int64 { return start.Add(time.Duration(minutes) * time.Minute).Unix() }
	const modelName = "p90-boundary"

	logs := []model.RelayLog{
		// 三个正首字样本：100 / 200 / 1000 → P90（ceil(3*0.9)-1 = 2）= 1000。
		{ID: 4101, Time: at(1), RequestModelName: modelName, ActualModelName: modelName, OutputTokens: 400, Ftut: 100, UseTime: 2000},
		{ID: 4102, Time: at(2), RequestModelName: modelName, ActualModelName: modelName, OutputTokens: 400, Ftut: 200, UseTime: 2000},
		{ID: 4103, Time: at(3), RequestModelName: modelName, ActualModelName: modelName, OutputTokens: 400, Ftut: 1000, UseTime: 3000},
		// 有首字的失败行：进 failed，不带首字样本。
		{ID: 4104, Time: at(4), RequestModelName: modelName, ActualModelName: modelName, Error: "upstream 500", Ftut: 50000, UseTime: 60000},
		// 无首字的成功行（非流式）：不是首字样本。
		{ID: 4105, Time: at(5), RequestModelName: modelName, ActualModelName: modelName, OutputTokens: 400, Ftut: 0, UseTime: 2000},
		// 干净行：首字 300。
		{ID: 4106, Time: at(6), RequestModelName: modelName, ActualModelName: modelName, OutputTokens: 400, Ftut: 300, UseTime: 2000},
		// 异常倒挂行（Ftut > UseTime）：不进首字样本。
		{ID: 4107, Time: at(7), RequestModelName: modelName, ActualModelName: modelName, OutputTokens: 400, Ftut: 9000, UseTime: 2000},
		// 仅带 error_status>=400 的失败行：不进首字样本。
		{ID: 4108, Time: at(8), RequestModelName: modelName, ActualModelName: modelName, ErrorStatus: 502, Ftut: 8000, UseTime: 9000},
	}
	if err := db.GetDB().WithContext(ctx).Create(&logs).Error; err != nil {
		t.Fatalf("create logs: %v", err)
	}

	health, err := ModelHourlyHealth(ctx)
	if err != nil {
		t.Fatalf("model health: %v", err)
	}
	found := false
	for _, provider := range health.Providers {
		for _, item := range provider.Models {
			if item.Model != modelName {
				continue
			}
			found = true
			// 7 行无 Error 串 + 1 行带 Error 串。
			if item.Summary.RequestSuccess != 7 || item.Summary.RequestFailed != 1 {
				t.Fatalf("计数口径变了: %#v", item.Summary)
			}
			// 首字样本 = {100, 200, 1000, 300}（失败行、Ftut=0、Ftut>UseTime、error_status=502 均被挡掉）→ P90 = 1000。
			if item.Summary.FirstTokenP90Ms != 1000 {
				t.Fatalf("首字 P90 = %d, 期望 1000（失败行、0 首字与异常倒挂行都不该进样本）", item.Summary.FirstTokenP90Ms)
			}
			// 吞吐样本与首字样本互相独立：见下一条用例的精确对照，这里只要求它确实有样本。
			if item.Summary.AvgThroughputSamples == 0 {
				t.Fatalf("吞吐样本数不该是 0: %#v", item.Summary)
			}
			return
		}
	}
	if !found {
		t.Fatalf("模型 %s 没有出现在模型健康聚合里: %#v", modelName, health.Providers)
	}
}

// TestModelHealthNoValidFirstTokenSamplesIsSentinel 全部样本都无效时，首字 P90 保持 0 哨兵；
// 同时吞吐样本数可以是 0（两者都不该被编成 0ms / 0.0 tok/s 的"实测值"）。
func TestModelHealthNoValidFirstTokenSamplesIsSentinel(t *testing.T) {
	ctx := setupRelayLogTest(t)

	now := time.Now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	at := func(minutes int) int64 { return start.Add(time.Duration(minutes) * time.Minute).Unix() }
	const modelName = "p90-empty"

	logs := []model.RelayLog{
		// 首字 0 / 负数：都不是样本。
		{ID: 4201, Time: at(1), RequestModelName: modelName, ActualModelName: modelName, OutputTokens: 0, Ftut: 0, UseTime: 900},
		{ID: 4202, Time: at(2), RequestModelName: modelName, ActualModelName: modelName, OutputTokens: 0, Ftut: -10, UseTime: 900},
		// 有首字的失败行：也不进样本。
		{ID: 4203, Time: at(3), RequestModelName: modelName, ActualModelName: modelName, Error: "upstream failed", Ftut: 700, UseTime: 3000},
	}
	if err := db.GetDB().WithContext(ctx).Create(&logs).Error; err != nil {
		t.Fatalf("create logs: %v", err)
	}

	health, err := ModelHourlyHealth(ctx)
	if err != nil {
		t.Fatalf("model health: %v", err)
	}
	for _, provider := range health.Providers {
		for _, item := range provider.Models {
			if item.Model != modelName {
				continue
			}
			if item.Summary.FirstTokenP90Ms != 0 {
				t.Fatalf("没有有效首字样本时必须是 0 哨兵, got %d", item.Summary.FirstTokenP90Ms)
			}
			// 唯一有输出的行输出 0 token（6 闸门第一关就不过），所以吞吐也没有样本。
			if item.Summary.AvgThroughputSamples != 0 || item.Summary.AvgThroughput != 0 {
				t.Fatalf("没有合格吞吐样本时不该编出中位数: %#v", item.Summary)
			}
			return
		}
	}
	t.Fatalf("模型 %s 没有出现在模型健康聚合里", modelName)
}

// TestModelRankFirstTokenP90AndThroughputSamplesStayIndependent 排行侧同一套聚合：
// 首字 0 / 失败行不进 P90；吞吐另有自己的 6 闸门样本数（后端闸门要求合格的首字窗口，
// 所以 Ftut=0 的行只进成功计数，既不进 P90 也不进吞吐样本）。
func TestModelRankFirstTokenP90AndThroughputSamplesStayIndependent(t *testing.T) {
	ctx := setupRelayLogTest(t)

	now := time.Now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	at := func(minutes int) int64 { return start.Add(time.Duration(minutes) * time.Minute).Unix() }
	const modelName = "rank-p90"

	logs := []model.RelayLog{
		// 没有首字样本：不进 P90，也过不了后端吞吐闸门（闸门本身要求合格的首字窗口）。
		{ID: 4301, Time: at(1), RequestModelName: modelName, ActualModelName: modelName, OutputTokens: 400, Ftut: 0, UseTime: 2000},
		// 首字样本 150 + 合格吞吐样本（400 / (2s-150ms)）。
		{ID: 4302, Time: at(2), RequestModelName: modelName, ActualModelName: modelName, OutputTokens: 400, Ftut: 150, UseTime: 2000},
		// 失败行：既不进首字样本也不进吞吐样本。
		{ID: 4303, Time: at(3), RequestModelName: modelName, ActualModelName: modelName, Error: "boom", Ftut: 999, OutputTokens: 400, UseTime: 5000},
	}
	if err := db.GetDB().WithContext(ctx).Create(&logs).Error; err != nil {
		t.Fatalf("create logs: %v", err)
	}

	rank, err := ModelRequestRank(ctx)
	if err != nil {
		t.Fatalf("model rank: %v", err)
	}
	for _, item := range rank {
		if item.Model != modelName {
			continue
		}
		if item.FirstTokenP90Ms != 150 {
			t.Fatalf("首字 P90 = %d, 期望只采信唯一有效的 150", item.FirstTokenP90Ms)
		}
		if item.AvgThroughputSamples != 1 {
			t.Fatalf("吞吐样本数 = %d, 期望 1（Ftut=0 与失败行都进不了 6 闸门样本）", item.AvgThroughputSamples)
		}
		if item.AvgThroughput <= 0 {
			t.Fatalf("吞吐中位数不该被压成 0: %f", item.AvgThroughput)
		}
		return
	}
	t.Fatalf("模型 %s 没有出现在模型排行里", modelName)
}
