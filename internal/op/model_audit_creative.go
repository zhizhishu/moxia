package op

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	tmodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"gorm.io/gorm"
)

// 鹈鹕测试（创作题并排看）的数据层。
//
// 每个模型只发 1 次请求，走渠道检测的同一条出站链路（执行体在 handlers 的
// creative worker 里），并且**先扣每日检测额度**（ModelAuditBudgetReserve）再入队：
// 它和定时体检花的是同一份钱。结果只给人看，不打分、不进任何结论。

// 题目种类。
const (
	CreativeKindPelican = "pelican"
	CreativeKindHTML    = "html"
	CreativeKindCustom  = "custom"
)

// 固定题目原文。鹈鹕题就是社区里那道原题，一个字不改，图才能跟别处的对上。
const (
	CreativePelicanPrompt = "Generate an SVG of a pelican riding a bicycle"
	CreativeHTMLPrompt    = "Create a single self-contained HTML page (inline CSS and JavaScript, no external files or network requests) that shows an animated pelican riding a bicycle. Reply with the complete HTML document in one code block."
)

const (
	// creativeRetention 未收藏的图保留 7 天。
	creativeRetention = 7 * 24 * time.Hour
	// CreativeMaxTargets 一轮最多几个模型：每个都是一笔真实请求。
	CreativeMaxTargets = 12
	// CreativeMaxPromptRunes 自己写的题最长多少字。
	CreativeMaxPromptRunes = 4000
)

// ErrCreativeBudget 今天的检测额度不够这一轮。
var ErrCreativeBudget = errors.New("今天的检测额度不够了")

// CreativeTarget 一轮里的一个模型。
type CreativeTarget struct {
	ChannelID int    `json:"channel_id"`
	Model     string `json:"model"`
}

// CreativePromptFor 按种类给出要发的题目。custom 用用户写的。
func CreativePromptFor(kind, custom string) (string, error) {
	switch kind {
	case CreativeKindPelican:
		return CreativePelicanPrompt, nil
	case CreativeKindHTML:
		return CreativeHTMLPrompt, nil
	case CreativeKindCustom:
		p := strings.TrimSpace(custom)
		if p == "" {
			return "", errors.New("自己写的题不能是空的")
		}
		if utf8.RuneCountInString(p) > CreativeMaxPromptRunes {
			return "", fmt.Errorf("题目太长了（最多 %d 个字）", CreativeMaxPromptRunes)
		}
		return p, nil
	default:
		return "", fmt.Errorf("不认识的题目种类 %q", kind)
	}
}

func newCreativeRoundID(now time.Time) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("r%s-%s", now.Format("20060102150405"), hex.EncodeToString(b[:]))
}

// ModelAuditCreativeEnqueue 发起一轮：校验 → 扣额度 → 每个模型一行 pending。
//
// 首发计划额度、控制行与各张图同事务提交。失败时都不扣不写。
func ModelAuditCreativeEnqueue(ctx context.Context, kind, customPrompt string, targets []CreativeTarget, now time.Time) (string, []int64, error) {
	return ModelAuditCreativeEnqueueWithEffort(ctx, kind, customPrompt, "", targets, now)
}

func creativeRoundEffort(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "high", nil
	}
	if tmodel.IsEffortOff(raw) {
		return "off", nil
	}
	if tmodel.IsKnownEffort(raw) {
		return tmodel.CanonicalEffort(raw), nil
	}
	return "", errors.New("reasoning_effort 必须是 off、low、medium、high、xhigh 或 max")
}

// ModelAuditCreativeEnqueueWithEffort validates the requested effort before reserving quota.
func ModelAuditCreativeEnqueueWithEffort(ctx context.Context, kind, customPrompt, effort string, targets []CreativeTarget, now time.Time) (string, []int64, error) {
	return ModelAuditCreativeEnqueueControlled(ctx, kind, customPrompt, effort, targets, false, now)
}
func ModelAuditCreativeEnqueueControlled(ctx context.Context, kind, customPrompt, effort string, targets []CreativeTarget, autoRetryInvalid bool, now time.Time) (string, []int64, error) {
	effort, err := creativeRoundEffort(effort)
	if err != nil {
		return "", nil, err
	}
	prompt, err := CreativePromptFor(strings.TrimSpace(kind), customPrompt)
	if err != nil {
		return "", nil, err
	}
	kind = strings.TrimSpace(kind)

	type resolved struct {
		target CreativeTarget
		name   string
	}
	clean := make([]resolved, 0, len(targets))
	seen := map[string]struct{}{}
	for _, t := range targets {
		t.Model = strings.TrimSpace(t.Model)
		if t.ChannelID <= 0 || t.Model == "" {
			continue
		}
		key := fmt.Sprintf("%d\x00%s", t.ChannelID, t.Model)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		ch, err := ChannelGet(t.ChannelID, ctx)
		if err != nil || ch == nil {
			return "", nil, fmt.Errorf("渠道 #%d 不存在", t.ChannelID)
		}
		// 只有聊天类渠道能回一段文字：图片/嵌入渠道发过去只会白扣一次额度。
		if !outbound.IsChatChannelType(ch.Type) {
			return "", nil, fmt.Errorf("渠道「%s」不是聊天类渠道，出不了 SVG/HTML", ch.Name)
		}
		clean = append(clean, resolved{target: t, name: ch.Name})
	}
	if len(clean) == 0 {
		return "", nil, errors.New("至少选一个模型")
	}
	if len(clean) > CreativeMaxTargets {
		return "", nil, fmt.Errorf("一轮最多 %d 个模型", CreativeMaxTargets)
	}

	roundID := newCreativeRoundID(now)
	ids := make([]int64, 0, len(clean))
	err = creativeBudgetTransaction(ctx, now, func(tx *gorm.DB, charge func(int) error) error {
		if err := charge(len(clean)); err != nil {
			return err
		}
		if err := tx.Create(&model.ModelAuditCreativeRound{RoundID: roundID, Mode: "open", Revision: 1, AutoRetryInvalid: autoRetryInvalid}).Error; err != nil {
			return err
		}
		for _, r := range clean {
			row := model.ModelAuditCreative{
				RoundID: roundID, AutoRetryInvalid: autoRetryInvalid, Generation: 1, MaxRetries: 2,
				ReasoningEffort: model.CreativeSafeString(effort),
				ChannelID:       r.target.ChannelID,
				ChannelName:     r.name,
				Model:           r.target.Model,
				Kind:            kind,
				Prompt:          prompt,
				Status:          model.CreativePending,
				CreatedAt:       now,
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			ids = append(ids, row.ID)
		}
		return nil
	})
	if err != nil {
		return "", nil, fmt.Errorf("鹈鹕测试入队失败: %w", err)
	}
	return roundID, ids, nil
}

// CreativeRound 历史轮次列表的一行。
type CreativeRound struct {
	ReasoningEffort model.CreativeSafeString `json:"reasoning_effort"`
	RoundID         string                   `json:"round_id"`
	Kind            string                   `json:"kind"`
	Prompt          string                   `json:"prompt"`
	CreatedAt       time.Time                `json:"created_at"`
	Total           int                      `json:"total"`
	Active          int                      `json:"active"`
	Pinned          int                      `json:"pinned"`
}

// creativePinnedRoundCap 额外带出来的收藏轮次上限：收藏的轮次不会被 7 天清理删掉，
// 数量会一直长，所以给个上限，免得列表越拉越长。
const creativePinnedRoundCap = 100

// ModelAuditCreativeRounds 最近的轮次（新的在前）。
//
// 取「最近 limit 轮」并上「任何有收藏的轮次」：收藏的老图不该因为轮次太老就从
// 列表里消失、找不到。两段按 last_id 排序去重后一起返回。
func ModelAuditCreativeRounds(ctx context.Context, limit int) ([]CreativeRound, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	type row struct {
		RoundID string
		LastID  int64
		Total   int
		Active  int
		Pinned  int
	}
	const aggSelect = "round_id, MAX(id) AS last_id, COUNT(*) AS total, " +
		"SUM(CASE WHEN status IN ('pending','running','paused','retry_wait') THEN 1 ELSE 0 END) AS active, " +
		"SUM(CASE WHEN pinned THEN 1 ELSE 0 END) AS pinned"

	var recent []row
	if err := db.GetDB().WithContext(ctx).Model(&model.ModelAuditCreative{}).
		Select(aggSelect).Group("round_id").Order("last_id DESC").Limit(limit).
		Scan(&recent).Error; err != nil {
		return nil, err
	}
	var pinned []row
	if err := db.GetDB().WithContext(ctx).Model(&model.ModelAuditCreative{}).
		Select(aggSelect).Group("round_id").
		Having("SUM(CASE WHEN pinned THEN 1 ELSE 0 END) > 0").
		Order("last_id DESC").Limit(creativePinnedRoundCap).
		Scan(&pinned).Error; err != nil {
		return nil, err
	}

	merged := make(map[string]row, len(recent)+len(pinned))
	order := make([]string, 0, len(recent)+len(pinned))
	for _, list := range [][]row{recent, pinned} {
		for _, r := range list {
			if _, dup := merged[r.RoundID]; dup {
				continue
			}
			merged[r.RoundID] = r
			order = append(order, r.RoundID)
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return merged[order[i]].LastID > merged[order[j]].LastID })

	out := make([]CreativeRound, 0, len(order))
	for _, roundID := range order {
		r := merged[roundID]
		var first model.ModelAuditCreative
		if err := db.GetDB().WithContext(ctx).Select("kind, prompt, created_at, reasoning_effort").
			Where("round_id = ?", r.RoundID).Order("id ASC").First(&first).Error; err != nil {
			continue
		}
		out = append(out, CreativeRound{
			RoundID: r.RoundID, Kind: first.Kind, Prompt: first.Prompt, CreatedAt: first.CreatedAt,
			ReasoningEffort: first.ReasoningEffort, Total: r.Total, Active: r.Active, Pinned: r.Pinned,
		})
	}
	return out, nil
}

// ModelAuditCreativeList 一轮里的全部图（按发起顺序）。
//
// Omit(png_data)：PNG 字节不进列表（鹈鹕页 3 秒轮询一次，拖上 MB 级字节会白耗；
// 前端靠 png_size 判断有没有 PNG），要字节走 ModelAuditCreativeGetPNG。
// pending 行另外带 queue_position（全局 FIFO 队位，见 model_audit_creative_queue.go）。
func ModelAuditCreativeList(ctx context.Context, roundID string) ([]model.ModelAuditCreative, error) {
	roundID = strings.TrimSpace(roundID)
	if roundID == "" {
		return nil, errors.New("缺少轮次")
	}
	return creativeListRound(ctx, roundID)
}

// ModelAuditCreativePin 收藏 / 取消收藏。
func ModelAuditCreativePin(ctx context.Context, id int64, pinned bool) error {
	res := db.GetDB().WithContext(ctx).Model(&model.ModelAuditCreative{}).Where("id = ?", id).Update("pinned", pinned)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		var n int64
		db.GetDB().WithContext(ctx).Model(&model.ModelAuditCreative{}).Where("id = ?", id).Count(&n)
		if n == 0 {
			return gorm.ErrRecordNotFound
		}
	}
	return nil
}

// ErrCreativeRunning 这张图正在出，删不了。
var ErrCreativeRunning = errors.New("这张图正在出，等它出完再删")

// ModelAuditCreativeDelete 删一张。仅允许删除终态。
func ModelAuditCreativeDelete(ctx context.Context, id int64) error {
	var row model.ModelAuditCreative
	if err := db.GetDB().WithContext(ctx).Select("id, status").Where("id = ?", id).First(&row).Error; err != nil {
		return err
	}
	if !model.IsCreativeTerminalStatus(row.Status) {
		return ErrCreativeRunning
	}
	res := db.GetDB().WithContext(ctx).
		Where("id = ? AND status IN ?", id, creativeTerminalStates).Delete(&model.ModelAuditCreative{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrCreativeRunning
	}
	return nil
}

// ModelAuditCreativeClearUnpinned 删掉所有没收藏、已经出完的图。还在排队/在出的不动。
func ModelAuditCreativeClearUnpinned(ctx context.Context) (int64, error) {
	res := db.GetDB().WithContext(ctx).
		Where("pinned = ? AND status IN ?", false, creativeTerminalStates).
		Delete(&model.ModelAuditCreative{})
	return res.RowsAffected, res.Error
}

// ModelAuditCreativePurge 自动清理：7 天前、没收藏、已经出完的图。
func ModelAuditCreativePurge(ctx context.Context, now time.Time) (int64, error) {
	cutoff := now.Add(-creativeRetention)
	return maintenancePurgeBatch(ctx, 200, func(tx *gorm.DB) *gorm.DB {
		return tx.Model(&model.ModelAuditCreative{}).
			Where("pinned = ? AND COALESCE(finished_at, created_at) < ? AND status IN ?", false, cutoff, creativeTerminalStates)
	}, func(q *gorm.DB) *gorm.DB { return q.Delete(&model.ModelAuditCreative{}) })
}

// creativePNGHeader 是 PNG 文件头：上传的字节必须以它开头（前端 canvas toBlob
// 出来的就是 PNG；验一下头，谁手滑传别的东西也进不了库）。
var creativePNGHeader = []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}

// ModelAuditCreativeSetPNG 存一张前端渲染完成后自动上传的 PNG。
//
// 防重复上传是硬规则：只在「已出完且还没有 PNG」的行上写，第一次成功后
// stored=true；再来一次 stored=false、字节不动（UPDATE 的 WHERE 里带 png_size = 0，
// 并发下也只有一个赢家）。行不在返回 gorm.ErrRecordNotFound；还没出完/出错的
// 行不接受 PNG。
func ModelAuditCreativeSetPNG(ctx context.Context, id int64, data []byte, generation ...int) (stored bool, err error) {
	if len(data) == 0 {
		return false, errors.New("PNG 是空的")
	}
	if len(data) > model.CreativeMaxPNGBytes {
		return false, fmt.Errorf("PNG 太大了（%d KB，上限 %d MB）", len(data)/1024, model.CreativeMaxPNGBytes>>20)
	}
	if !bytes.HasPrefix(data, creativePNGHeader) {
		return false, errors.New("不是 PNG（文件头对不上）")
	}
	var row model.ModelAuditCreative
	if err := db.GetDB().WithContext(ctx).Select("id, status, generation").Where("id = ?", id).First(&row).Error; err != nil {
		return false, err
	}
	if len(generation) > 0 && generation[0] != row.EffectiveGeneration() {
		return false, nil
	}
	if row.Status != model.CreativeDone {
		return false, errors.New("这张图不在「出完」状态，不能存 PNG")
	}
	res := db.GetDB().WithContext(ctx).Model(&model.ModelAuditCreative{}).
		Where("id = ? AND "+creativeGenSQL+" AND status = ? AND COALESCE(png_size, 0) = ?", id, row.EffectiveGeneration(), model.CreativeDone, 0).
		Updates(map[string]any{"png_data": data, "png_size": len(data)})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// ModelAuditCreativeGetPNG 取一张图的 PNG 字节。行不在返回 gorm.ErrRecordNotFound；
// 行在但还没存过 PNG（png_size = 0）返回 (nil, nil)，调用方自己给「没有 PNG」的响应。
func ModelAuditCreativeGetPNG(ctx context.Context, id int64) ([]byte, error) {
	var row model.ModelAuditCreative
	if err := db.GetDB().WithContext(ctx).Select("png_data").Where("id = ?", id).First(&row).Error; err != nil {
		return nil, err
	}
	if len(row.PNGData) == 0 {
		return nil, nil
	}
	return row.PNGData, nil
}
