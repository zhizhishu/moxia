package op

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify/numberdist"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"gorm.io/gorm"
)

// hlwy 基准对照的排队语义。
//
// 与普通检测共用同一张任务/结果表、同一把入队锁、同一套租约与回收循环，
// 但执行体完全不同：这里是 N 次串行的「一个数字」采样，钱是按时序一格格花出去的，
// 因此账目必须**逐格**落库，而不是等整轮跑完再写一份汇总。
//
// 三条不可动摇的规则：
//  1. 每一次采样**先记账再发包**（预留），所以 started_slots 是「可能已经花掉的钱」
//     的保守上界；崩溃只会留下 unresolved，不会让钱凭空消失。
//  2. 领取之后**绝不重跑**：租约过期只证明心跳停了，不证明上游没收到请求，
//     重跑就是替用户再买一次单。中断就标 interrupted，保留已采到的证据。
//  3. 所有权 = (status=running, attempt=领取时自增的值, 租约未过期)。
//     所有运行期写入都带这三条断言，过期租约被回收后再复活的那次运行写不进来。
const (
	// HlwySampleTimeout 是单次采样的超时上限。
	//
	// 它必须比整轮超时小得多，也要和「整轮超时」区分开：一次采样超时只说明这一格
	// 没采到（failed），整轮继续；而整轮超时意味着这一轮到此为止（timed_out）。
	// 两者混成一个错误码，报告里就再也分不清「手气差」和「跑不完」。
	HlwySampleTimeout = 60 * time.Second

	// hlwySecondsPerSample 每次采样在基础时长之外追加的秒数。
	hlwySecondsPerSample = 10

	// HlwyMinRunTimeoutSeconds 是整轮采样的基础时长。
	HlwyMinRunTimeoutSeconds = 300

	// HlwyMaxRunTimeoutSeconds 是整轮采样的上限（30 分钟），
	// 与旧检测放大后的上限同一口径，避免出现第二种「最长能跑多久」。
	HlwyMaxRunTimeoutSeconds = AuditScaledMaxTimeoutSeconds
)

// hlwy 排队路径的哨兵错误。调用方靠它们区分「被取消」「抢不到」「名额用完」，
// 而不是去解析错误字符串。
var (
	// ErrHlwyJobCanceled 任务已被用户取消：不再预留新的采样槽位。
	ErrHlwyJobCanceled = errors.New("hlwy 对照任务已取消")
	// ErrHlwyNotPending 结果已经不是待跑状态（别人先领走了，或已经终态）。
	ErrHlwyNotPending = errors.New("hlwy 对照结果不是待跑状态")
	// ErrHlwyOwnershipLost 这次运行已经不再拥有该结果（租约过期/被回收/报告被别人改过）。
	ErrHlwyOwnershipLost = errors.New("hlwy 对照结果的执行权已不属于本次运行")
	// ErrHlwySlotsExhausted 计划内的采样槽位已经全部用满。
	ErrHlwySlotsExhausted = errors.New("hlwy 采样槽位已用满")
)

// HlwyRunTimeout 按采样次数算整轮超时：min(300 + 10*N, 1800) 秒。
//
// 采样是串行的，单次最长 60 秒：沿用旧检测那个 300 秒封顶，100 次采样会在半路
// 被整轮超时掐断，留下一份「超时结束」的半份证据。这里按次数放大，并把上限压在
// 30 分钟——再长就该有人看看是不是卡住了，而不是让它继续烧额度。
func HlwyRunTimeout(samples int) int {
	if samples <= 0 {
		samples = model.HlwyDefaultSamples
	}
	total := HlwyMinRunTimeoutSeconds + hlwySecondsPerSample*samples
	if total > HlwyMaxRunTimeoutSeconds {
		total = HlwyMaxRunTimeoutSeconds
	}
	return total
}

// HlwyEnqueueInput 是入队时客户端**能**决定的三件事。
//
// 其余一切（候选基准、采样超时、整轮超时）都由服务端在入队那一刻定死并冻结进
// 任务行：客户端可以指定「跟谁比」，但不能指定「拿什么分布去比」——否则一份自造的
// 分布就能把相似度刷到想要的位置。
type HlwyEnqueueInput struct {
	Samples    int
	BaselineID string
	ProtocolID string
}

// ModelAuditEnqueueHlwy 入队一轮 hlwy 基准对照。
//
// 与普通检测相同的部分：一次只允许一个模型；同一个 (渠道, 模型) 已经在排队或
// 正在跑就不再入队（重复点击、多标签页都会走到这里，而每一次都是钱）；任务行与
// 结果行在同一个事务里落地。
//
// 刻意**不同**的部分：
//   - 采样次数只允许 100/200，超时由采样次数算出，不接受调用方指定；
//   - 不绑定日志、不跑探针：这不是在查某条日志，也没有探针集合；
//   - 候选基准在这里冻结成完整快照写进 OptionsJSON，运行期不再回查目录；
//   - 开关只拦**新入队**：关掉之后在途任务照旧跑到终态。
func ModelAuditEnqueueHlwy(ctx context.Context, in ModelAuditEnqueueInput) (int64, error) {
	if kind := strings.TrimSpace(in.Kind); kind != "" && kind != model.AuditKindHlwy {
		return 0, fmt.Errorf("hlwy 入队的任务种类必须是 %q，收到 %q", model.AuditKindHlwy, kind)
	}
	if in.Hlwy == nil {
		return 0, errors.New("hlwy 对照缺少 hlwy 参数")
	}
	// 普通检测的入参一个都不许混进来：探针集合会被写进任务行、日志引用会让
	// 结果看起来像「某条日志的结论」、手工超时会和按次数算出来的超时打架。
	if len(in.Probes) > 0 {
		return 0, errors.New("hlwy 对照不接受探针（probes 必须为空）")
	}
	if in.LogID != 0 {
		return 0, errors.New("hlwy 对照不绑定日志（log_id 必须为 0）")
	}
	if in.TimeoutSeconds != 0 {
		return 0, errors.New("hlwy 对照的整轮超时由采样次数算出，不接受手工指定")
	}
	if trigger := strings.TrimSpace(in.Trigger); trigger != "" && trigger != "manual" {
		return 0, fmt.Errorf("hlwy 对照只支持手动触发，收到 %q", trigger)
	}

	models := make([]string, 0, len(in.Models))
	seen := make(map[string]struct{}, len(in.Models))
	for _, m := range in.Models {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		if _, dup := seen[m]; dup {
			continue
		}
		seen[m] = struct{}{}
		models = append(models, m)
	}
	if len(models) == 0 {
		return 0, errors.New("至少要选一个模型")
	}
	// 一轮就是一个模型的 N 次采样。允许多个模型会让「这一轮的账」变成几份账的
	// 混合，而报告里的 counts/sufficiency 只有一套。
	if len(models) > 1 {
		return 0, fmt.Errorf("hlwy 对照一次只能测一个模型，收到 %d 个", len(models))
	}

	samples := in.Hlwy.Samples
	if samples != model.HlwyDefaultSamples && samples != model.HlwyMaxSamples {
		return 0, fmt.Errorf("采样次数只能 %d 或 %d，收到 %d",
			model.HlwyDefaultSamples, model.HlwyMaxSamples, samples)
	}
	if protocolID := strings.TrimSpace(in.Hlwy.ProtocolID); protocolID != numberdist.ProtocolID {
		return 0, fmt.Errorf("不支持的协议 %q（只支持 %q）", protocolID, numberdist.ProtocolID)
	}
	baselineID := strings.TrimSpace(in.Hlwy.BaselineID)
	if baselineID == "" {
		return 0, errors.New("缺少主对照基准 id")
	}

	// 闸门放在花钱之前的第一位：关着的时候连渠道都不查。
	enabled, err := SettingGetBool(model.SettingKeyModelAuditHlwyEnabled)
	if err != nil {
		return 0, fmt.Errorf("hlwy 对照开关不可读: %w", err)
	}
	if !enabled {
		return 0, fmt.Errorf("hlwy 基准对照未启用（%s）", model.SettingKeyModelAuditHlwyEnabled)
	}

	if in.ChannelID <= 0 {
		return 0, errors.New("渠道不能为空")
	}
	channel, err := ChannelGet(in.ChannelID, ctx)
	if err != nil {
		return 0, errors.New("渠道不存在")
	}
	// 只对 chat 家族采样：图片/嵌入/决策模型渠道要么没有「回一个数字」这回事，
	// 要么请求体会被重新组装成另一种形状，采到的数字不是同一道题。在这里挡住，
	// 报错发生在零上游请求之前。
	if !outbound.IsChatChannelType(channel.Type) {
		return 0, fmt.Errorf("渠道类型 %d 不支持 hlwy 数字采样（需要 chat 家族）", int(channel.Type))
	}

	resolved, err := HlwyBaselineResolve(ctx, baselineID)
	if err != nil {
		return 0, err
	}
	candidates, err := hlwyEnqueueCandidates(resolved.Baseline)
	if err != nil {
		return 0, err
	}
	opts := model.HlwyOptions{
		Samples:    samples,
		BaselineID: resolved.Baseline.ID,
		ProtocolID: numberdist.ProtocolID,
		Candidates: candidates,
	}
	optionsJSON, err := opts.Encode()
	if err != nil {
		return 0, fmt.Errorf("hlwy 选项不可用: %w", err)
	}

	// 查重 → 建任务同样是不可分割的动作，理由与普通检测完全一致（见 ModelAuditEnqueue）。
	// 这里刻意**不按种类过滤**：同一渠道同一个模型的采样，不管挂着哪种任务名，
	// 打的都是同一个上游、花的是同一笔钱；跨种类去重才能真的挡住重复付费。
	auditEnqueueMu.Lock()
	defer auditEnqueueMu.Unlock()

	var inflight []string
	if err := db.GetDB().WithContext(ctx).
		Model(&model.ModelAuditResult{}).
		Where("channel_id = ? AND status IN ?",
			channel.ID, []string{model.AuditResultPending, model.AuditResultRunning, hlwyPaused, hlwyPausing}).
		Distinct().
		Pluck("model", &inflight).Error; err != nil {
		return 0, err
	}
	resolve := func(name string) string {
		if mapped, ok := model.ModelMappingLookup(channel.ModelMapping, name); ok {
			return mapped
		}
		return name
	}
	for _, existing := range inflight {
		for _, name := range models {
			if resolve(name) == resolve(existing) {
				return 0, ErrAuditAlreadyQueued
			}
		}
	}

	if auditEnqueueBetweenCheckAndInsert != nil {
		auditEnqueueBetweenCheckAndInsert()
	}

	job := model.ModelAuditJob{
		ChannelID:      channel.ID,
		ChannelName:    channel.Name,
		Status:         model.AuditJobQueued,
		Total:          1,
		Probes:         "",
		TimeoutSeconds: HlwyRunTimeout(samples),
		Kind:           model.AuditKindHlwy,
		OptionsJSON:    optionsJSON,
		Trigger:        "manual",
	}
	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&job).Error; err != nil {
			return err
		}
		res := model.ModelAuditResult{
			JobID:       job.ID,
			ChannelID:   channel.ID,
			ChannelName: channel.Name,
			Model:       models[0],
			Status:      model.AuditResultPending,
		}
		return tx.Create(&res).Error
	}); err != nil {
		return 0, fmt.Errorf("hlwy 对照入队失败: %w", err)
	}
	return job.ID, nil
}

// hlwyEnqueueCandidates 组装本轮冻结的候选基准：主对照在前，其余内置件在后。
//
// 主对照放第一位是为了让「我先选的那份」在报告里可读；顺序不影响打分（分数按
// overall 降序排）。超上限时报错而不截断：悄悄丢掉一份候选，界面就会少一行排名，
// 而用户以为那就是全部可比对象。
func hlwyEnqueueCandidates(chosen numberdist.Baseline) ([]numberdist.Baseline, error) {
	if err := model.ValidateHlwyBaseline(chosen); err != nil {
		return nil, fmt.Errorf("主对照基准不可用: %w", err)
	}
	builtins, err := numberdist.LoadBuiltins()
	if err != nil {
		return nil, fmt.Errorf("加载内置基准失败: %w", err)
	}
	out := make([]numberdist.Baseline, 0, len(builtins)+1)
	out = append(out, model.HlwySnapshotOf(chosen))
	for _, b := range builtins {
		if b.ID == chosen.ID {
			continue
		}
		out = append(out, model.HlwySnapshotOf(b))
	}
	if len(out) > model.HlwyMaxCandidates {
		return nil, fmt.Errorf("候选基准 %d 份超过上限 %d", len(out), model.HlwyMaxCandidates)
	}
	return out, nil
}
