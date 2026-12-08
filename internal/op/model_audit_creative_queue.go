package op

import (
	"context"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// 鹈鹕测试的全局 FIFO 排队位置。
//
// 队列只有一条：worker 用 ModelAuditCreativeClaimNext 按 id 升序取最早的一行 pending
// 占成 running，跟轮次、跟谁发起的都无关。所以一张图「排第几」只看它的 id 前面还有
// 多少行 running/pending：queue_position = 前面 running+pending 的行数 + 1，1 就是
// 下一个会被取走的（前面有一张在出 → 它是 2；一张在出的都没有 → 第一个就是 1）。
//
// 位置只在读列表时算、不落库（model 里那条字段 gorm:"-"）：队列一直在动，写死的数字
// 很快就过期，还得再为「什么时候重算」设计一遍（也就等于要加一次迁移）。

// creativeQueueStates 还在队列里的两种状态。终态（done/invalid/failed/timeout）不排队。
var creativeQueueStates = []string{model.CreativePending, model.CreativeRunning}

// creativeQueuePositions 一条轻量 SQL 取出全库 running+pending 的 id（按 id 升序），
// 算出每张 pending 的队列位置。
//
// 查询里只有这两种状态，所以「前面有几行」就是该行在结果里的下标：下标 i 的 pending
// 前面有 i 行（含 running 和在它前面入队的 pending），位置 = i + 1。running 不在排队，
// 不给位置；不在结果里的行（并发删掉/已被取走跑到终态）同样没有位置，调用方留 0。
func creativeQueuePositions(ctx context.Context) (map[int64]int, error) {
	var rows []model.ModelAuditCreative
	if err := db.GetDB().WithContext(ctx).Model(&model.ModelAuditCreative{}).
		Select("id, status").Where("status IN ?", creativeQueueStates).
		Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	positions := make(map[int64]int, len(rows))
	for i, row := range rows {
		if row.Status == model.CreativePending {
			positions[row.ID] = i + 1
		}
	}
	return positions, nil
}

// creativeAttachQueuePositions 给这一轮里的 pending 行补上队列位置，其余行保持 0。
//
// 结果里没有 pending 就一次查询都不发（页面每 3 秒轮询一次，不能白加 SQL）；有 pending
// 也只查一次（不是每张一行）。查失败只是没有队位——前端会回退到原来那句「排队中…」，
// 绝不能让看图这一件事跟着一起失败。
func creativeAttachQueuePositions(ctx context.Context, items []model.ModelAuditCreative) {
	waiting := false
	for _, item := range items {
		if item.Status == model.CreativePending {
			waiting = true
			break
		}
	}
	if !waiting {
		return
	}
	positions, err := creativeQueuePositions(ctx)
	if err != nil {
		// 队位是附送的：查不到就退回「排队中…」（前端缺字段的回退），不影响看图本身。
		log.Debugf("creative queue positions unavailable for %d rows: %v", len(items), err)
		return
	}
	for i := range items {
		if items[i].Status != model.CreativePending {
			continue
		}
		items[i].QueuePosition = positions[items[i].ID]
	}
}

// creativeListRound 读一轮的全部行（按发起顺序）并补上队列位置。
//
// 查询本身住在这里、而不是 ModelAuditCreativeList 里，是为了让 model_audit_creative.go
// 保持在 archguard 的历史行数上限内（那个文件已经顶到 602 行）；对外入口仍是
// ModelAuditCreativeList。
func creativeListRound(ctx context.Context, roundID string) ([]model.ModelAuditCreative, error) {
	var items []model.ModelAuditCreative
	err := db.GetDB().WithContext(ctx).Omit("png_data").
		Where("round_id = ?", roundID).Order("id ASC").Find(&items).Error
	if err != nil {
		return items, err
	}
	creativeAttachQueuePositions(ctx, items)
	return items, nil
}
