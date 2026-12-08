package task

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/safe"
)

// 图片异步任务执行器：把 image_tasks 表里还没出结果的行推到终态。
//
// 与 video_poll.go 的关系：那边是"提交过的任务在上游慢慢跑，我们隔一会儿问一次状态"，
// 这边是"提交时什么都没发给上游，真正的调用由这里发出"。所以本文件做的事更接近
// relay.ImagesHandler 的那一次转发，只是没有下游 writer 可写——结果只能落到行上。
//
// 它不碰同步图片路径的任何行为：同步版一次调用照旧自己转发、自己写下游。
const (
	// imageTaskPollInterval 是两轮的间隔。
	//
	// 取 5 秒的依据：契约让客户端 Retry-After: 3 秒来问一次，如果执行器 30 秒才
	// 动一次（照抄视频的间隔），客户端会连续看到十几次 processing 才开始真正生成。
	// 5 秒让"提交 → 开始生成"的延迟落在客户端看来只是一两个轮询周期。
	imageTaskPollInterval = 5 * time.Second

	// imageTaskPollBatchLimit 是单轮最多推进多少条。积压时一轮不跑到天亮。
	imageTaskPollBatchLimit = 20

	// imageTaskPollExpiredLimit 是单轮最多收口多少条过期任务。
	imageTaskPollExpiredLimit = 50

	// imageTaskPersistTimeout 是"把已经拿到的上游结果落库"的独立时限。
	//
	// 【为什么不能复用本轮的 ctx】整轮预算到点时，ctx 已经取消。一次**已经成功**的
	// 上游调用如果因为 `context deadline exceeded` 写不进库，这一单就白花了上游的钱
	// （下一轮会再打一次），客户端也永远拿不到图。终态落库是纯本地 DB 操作，
	// 用一个脱离整轮预算的短时限把它做完，比"尊重大局预算"重要得多。
	imageTaskPersistTimeout = 10 * time.Second

	// imageTaskRetention 是"已结算终态"任务行的保留期（维护清扫按它分批删行）。
	// 取 7 天：任务 24 小时后就查不到了（imageTaskTTL + 查询侧 404），再留一周给运维
	// 按 task_id 复核一条失败记录，之后连同 result_json 一起清掉。
	imageTaskRetention = 7 * 24 * time.Hour

	// imageTaskPurgeBatchLimit 是维护清扫单轮最多删多少行（5 分钟一轮，积压时多轮追平）。
	imageTaskPurgeBatchLimit = 200
)

// imageTaskSettlementAtomicSince 是"终态与钱在同一个事务里落地"这条修复的**进程启动边界**（unix 秒）。
//
// 为什么是自动的进程启动时刻而不是一个写死的发版日期：写死日期需要人工在发版时改一行，
// 改晚了就等于把"旧代码写的、结算无法证明"的行当成已结算去删（正是要避免的事）。
// 本进程启动之后写下的终态行一定出自本二进制：它的完成/退款事务把状态与钱一起落地，
// 因此可证；+1 秒是给同一秒内的旧进程尾巴留的余量。
//
// 【仍不能证明的行一律保留，不删】启动前就已经终态、又没有已结算配额收据的行：
// 失败行、token 口径的完成行都可能还有未落地的差额/退款（旧实现是 CAS 与动钱两笔），
// 它们会被永久保留——这是"保留未结算记录"的保守代价（表会留着这些老行，不会误删）。
// per_image / 存量口径的完成行是例外：那时完成结算的差额恒为 0（按交付张数结算是本批
// 之后才有的，预扣在提交时已扣完），本来就没有第二笔钱可落地。判据在 op.imageTaskPurgeScope。
var imageTaskSettlementAtomicSince = time.Now().Unix() + 1

// imageTaskRunRoundBudget 是"还要不要发起新的派发"的整轮预算：到点就不再从这一批里
// 挑下一条去发上游，剩下的留给下一轮。
//
// 【它不再是单条上游调用的上限】以前单条 ctx 直接挂在整轮 ctx 下面，两者取近：
// 两分钟的整轮预算会把一条已经发出去、只差结果回来的任务提前砍掉，白花一次上游的钱。
// 现在两条预算分开（见 executeOneImageTask 的 context.WithoutCancel）：整轮预算只管
// "要不要开始新的"，已经开始的那一条有自己的 imageTaskRunTaskTimeout。
//
// 改成 var 是为了让测试把它压到毫秒级（生产路径从不写它）。
var imageTaskRunRoundBudget = 2 * time.Minute

// imageTaskRunTaskTimeout 是**单条**上游调用的独立时限。
//
// 【与整轮预算脱钩】以前它嵌在整轮 ctx 下面（子 ctx 不会越过父 ctx），于是"两分钟的
// 整轮预算"实际上也是单条的上限：一条已经发出去、只差结果回来的任务会被提前砍掉，
// 白花一次上游的钱。现在单条 ctx 用 context.WithoutCancel 脱离整轮预算（见
// executeOneImageTask），两分钟的预算只管"还要不要开始新的"。
//
// 单条必须有独立时限的理由和 videoTaskPollTaskTimeout 一样：一条"连得上、握手完、
// 但对端一直不返回"的上游会吃光整轮预算，后面所有任务都被 `ctx.Err() != nil` 跳过，
// 而下一轮 ImageTaskListExecutable 仍按 id 升序从最老的那批开始 —— 同一个慢上游能持续
// 饿死别人的任务。
//
// 取 180 秒：图片生成正常 20–60 秒，3 分钟已经宽了三倍，足够兜住"慢但能出图"的上游；
// 同时远小于 imageTaskTTL（24h），异常任务不会因此每次都被重跑。
var imageTaskRunTaskTimeout = 180 * time.Second

// imageTaskRunConcurrency 是同时在飞的上游请求上限。
//
// 【必须限】图片上游按 key 限速，开太多只会集体 429 —— 用户看到的是"全都失败"
// 而不是"慢一点"。4 是个既能吃满单 key 配额、又不会把上游打爆的值。
//
// 改成 var 是为了让测试能把它压到 1（验证并发上限本身）。
var imageTaskRunConcurrency = 4

var (
	imageTaskPollOnce   sync.Once
	imageTaskPollStarts atomic.Int32
)

// ImageTaskPollStart 启动图片异步任务执行器（进程内单例）。
//
// 【绝不许改成 init() 自注册】理由与 VideoTaskPollStart 逐字相同：测试二进制绝不该
// 有无人管生命周期的后台写库者（internal/task/init.go 顶部那段注释，CI 实翻过）。
// 本执行器每一轮都读库、写库、还会真花用户的钱（预扣/退款）——靠 init() 自己起来
// 等于让每个 go test 用例都可能撞上一个正在遍历临时库的写者。
//
// 所以只在生产启动路径上由 internal/task/init.go 显式调用。
func ImageTaskPollStart() {
	imageTaskPollOnce.Do(func() {
		imageTaskPollStarts.Add(1)
		safe.SafeGo("image-task-poll", func() {
			ticker := time.NewTicker(imageTaskPollInterval)
			defer ticker.Stop()
			for range ticker.C {
				runImageTaskPollOnce()
			}
		})
	})
}

// runImageTaskPollOnce 跑一轮：先收口过期任务，再执行还没出结果的任务。
//
// 顺序是刻意的：先判死过期的，再取待执行列表。反过来的话，本轮刚被标失败的行
// 已经不在 processing 里了，但一条**恰好在本轮过期**的任务会被先执行一次
// （白花一次上游调用），或者更糟：执行成功后又过期 —— 而客户端早已按 404 处理。
//
// 与 video_poll.go 的一个区别：那里要为「判死前先问一次上游」切出独立的 sweep 预算，
// 因为那一步每条都要发一次可能挂死的上游请求。这里的过期清扫**不发任何上游请求**，
// 只做 CAS + 退款（都是本地 DB 操作），所以它不可能吃掉整轮预算；一轮的预算上限
// 由 imageTaskRunRoundBudget + 单条超时 + 并发上限 + 批次上限 共同兜住。
func runImageTaskPollOnce() {
	// 库没起来（例如只跑纯函数用例的测试二进制）就直接不干活，而不是在 nil 连接上 panic。
	if db.GetDB() == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), imageTaskRunRoundBudget)
	defer cancel()

	sweepExpiredImageTasks(ctx)

	tasks, err := op.ImageTaskListExecutable(ctx, time.Now().Unix(), imageTaskPollBatchLimit)
	if err != nil {
		log.Warnf("image task poll: list executable tasks failed: %v", err)
		return
	}
	if len(tasks) == 0 {
		return
	}
	runImageTaskBatch(ctx, tasks)
}

// runImageTaskBatch 以 imageTaskRunConcurrency 为上限并发执行一批任务，并等这一批
// **全部**结束才返回。
//
// 为什么不做"fire and forget"：那会让同一个 taskID 在下一轮被 ImageTaskListExecutable
// 再捞一次（本表没有 updated_at 可以把它推到队尾），同一条任务于是被反复执行、
// 反复扣一次上游配额。等这一批结束 = 每一轮都是自洽的一小段，最多慢，不会重复花。
func runImageTaskBatch(ctx context.Context, tasks []model.ImageTask) {
	concurrency := imageTaskRunConcurrency
	if concurrency <= 0 {
		// 0 会让下面的 channel 永远写不进去（整轮死锁）。这是配置错误，
		// 退回默认值而不是把执行器卡死。
		concurrency = 4
	}
	slots := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for _, task := range tasks {
		select {
		case <-ctx.Done():
			log.Warnf("image task poll: round budget reached, %d task(s) deferred to the next round", len(tasks))
			wg.Wait()
			return
		case slots <- struct{}{}:
		}
		wg.Add(1)
		task := task
		safe.SafeGo("image-task-run", func() {
			defer wg.Done()
			defer func() { <-slots }()
			executeOneImageTask(ctx, task)
		})
	}
	wg.Wait()
}

// executeOneImageTask 把一条任务推到终态。
//
// 三条出口都必须做两件事（契约硬要求）：推进状态、释放该任务的在途预留。
// 退款只在失败/过期时发生；没有配额收据时它与终态 CAS 在同一个事务里落地
// （op.ImageTaskFailSettled），有收据时由 op.UserQuotaImageTaskFinish 一并结清。
func executeOneImageTask(ctx context.Context, task model.ImageTask) {
	// 单条独立时限（见 imageTaskRunTaskTimeout）。
	//
	// 【WithoutCancel 是故意的】整轮预算是"还要不要再发新的"的闸，不是"已经发出去的
	// 这一条还能跑多久"的闸。不脱钩的话，排在后面的一条任务只剩整轮预算的零头，
	// 而它的上游明明还能在 180 秒内出图 —— 结果是白花一次上游调用、退款、让用户重发。
	// 脱钩后：新派发仍受整轮预算约束（runImageTaskBatch 的 select），已在飞的那一条
	// 只受自己的 180 秒约束。
	taskCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), imageTaskRunTaskTimeout)
	defer cancel()

	// 历史日志：终态时由赢得 CAS 的那一方写恰好一行（见 relay/images_async_log.go）。
	taskLog := relay.NewImageTaskLog(task)
	requestBody := []byte(task.RequestBody)
	if status, _, message, hit := relay.CheckImageTaskPolicyReplay(task.OwnerUserID, task.OwnerTokenID, requestBody); hit {
		failImageTask(task, message, taskLog, status)
		return
	}

	channel, err := op.ChannelGet(task.ChannelID, taskCtx)
	if err != nil {
		failImageTask(task, fmt.Sprintf("image channel %d is unavailable: %v", task.ChannelID, err), taskLog, 0)
		return
	}
	taskLog.SetChannel(channel)
	// 渠道在提交之后被停用/改型时，一律不许再往上打：停用的渠道要么是运维在排障、
	// 要么已经在下线；改成原生 Gemini 之类异步重放不了的类型，会让这条 OpenAI 形状的
	// 请求在上游必错。两者都是"不该发"，判失败并退款，而不是白花一次上游配额。
	if !channel.Enabled {
		failImageTask(task, fmt.Sprintf("image channel %d is disabled", channel.ID), taskLog, 0)
		return
	}
	if !relay.ImageTaskChannelSupportsAsyncReplay(channel.Type) {
		failImageTask(task, fmt.Sprintf("image channel %d type is not replayable by async image tasks", channel.ID), taskLog, 0)
		return
	}
	channelKey, found, enabled := imageTaskChannelKey(channel, task.ChannelKeyID)
	if !found {
		failImageTask(task, fmt.Sprintf("image channel key %d no longer exists on channel %d", task.ChannelKeyID, channel.ID), taskLog, 0)
		return
	}
	if !enabled {
		failImageTask(task, fmt.Sprintf("image channel key %d on channel %d is disabled", task.ChannelKeyID, channel.ID), taskLog, 0)
		return
	}

	taskLog.BeginUpstream()
	// 渠道闸门票属于**上游调用本身**（relay.ImageTaskRunUpstream）：准入在请求构造完
	// 之后，并发位与响应关闭都在那里收口（body 先关、并发位后还），封口紧贴真实 Do。
	// 本函数（跑在 runImageTaskBatch 开的 "image-task-run" goroutine 里、占着一个并发槽）
	// 只负责把结果推成终态：闸满（ErrImageTaskChannelGateBusy）推迟到下一轮重试，
	// 真派发过的失败才判终态并结算/退款。
	statusCode, body, failReason, runErr := relay.ImageTaskRunUpstream(
		taskCtx, channel, channelKey, task.Endpoint, task.Model, requestBody, taskLog,
	)
	taskLog.EndUpstream()
	if runErr != nil {
		if errors.Is(runErr, relay.ErrImageTaskChannelGateBusy) {
			// 渠道闸门满（并发位/RPM 名额占不到）：不判终态、不退款——一次上游
			// 请求都没发出去（零业务出站、也不封口），没有东西可退。把下一次可执行时间挪过一个轮询间隔，
			// 否则按 id 先进先出的队头 20 条全卡在同一个满渠道上时，后面其他渠道
			// 的任务永远进不了批（队头阻塞）。到点后它仍按 processing 被重新捞到，
			// 走完整挑选+闸门；期间一次上游都没打，谈不上重复计费。
			// 用 taskCtx（已脱离整轮预算）：这一次任务已经结束，把“下次再来”记下来
			// 不该因为整轮预算恰好到点而写成取消。
			if derr := op.ImageTaskDeferAttempt(taskCtx, task.ID, time.Now().Add(imageTaskPollInterval).Unix()); derr != nil {
				log.Warnf("image task %d defer after busy gate failed: %v", task.ID, derr)
			}
			return
		}
		// 上游没给结论（网络/超时/读失败）。这类"问不出结果"不重试：
		// 任务已经离开客户端视野很久，重试只会在同一个坏渠道上反复花钱；
		// 判失败并退款，让用户重新发一次。
		failImageTask(task, imageTaskRedactFailure(fmt.Sprintf("image generation request failed: %v", runErr)), taskLog, statusCode)
		return
	}
	if failReason != "" {
		// 同用户同内容重发（next-1130 第 2 件）：后台这一发才是上游真正给结论的地方。
		// 回包是明确的结构化政策拒绝时，把任务归属用户 + 这份提交的完整有序内容写进
		// 拦截表；普通 4xx/5xx 与网络失败都不写。判失败/退款的既有路径不改。
		relay.NoteImageTaskPolicyDenial(task.OwnerUserID, task.OwnerTokenID, task.ChannelID, statusCode, task.RequestModel, requestBody, body)
		failImageTask(task, imageTaskRedactFailure(failReason), taskLog, statusCode)
		return
	}

	// 结果准入（D-IMG-P1-2）：2xx 错误对象 / 空 data / 任何一项既没有可用 http(s) URL
	// 又没有"真的是 base64 且非空"的 b64_json / 整个结果超过 result 列的容量，都**不**能
	// 交付 —— 判 failed + 退款，绝不记一个空的 completed。
	// b64 图像字节原样落库（不再换成 "(omitted: N bytes)" 占位符）。
	resultJSON, imageURL, rejectReason := relay.ImageTaskResultPayloadChecked(body)
	if rejectReason != "" || (resultJSON == "" && imageURL == "") {
		if rejectReason == "" {
			rejectReason = fmt.Sprintf("upstream returned status %d without a usable image result", statusCode)
		}
		failImageTask(task, imageTaskRedactFailure(rejectReason), taskLog, statusCode)
		return
	}

	// 结算（纯计算）：按任务行上冻结的口径算出这一单最终收多少。最终价格跟着终态
	// 一起写进同一条 UPDATE，差额与终态在同一个事务里落地（见 op.ImageTaskCompleteSettled）。
	settlement := relay.ImageTaskSettle(task, body)

	now := time.Now().Unix()
	updates := map[string]any{
		"completed_at":  now,
		"result_json":   resultJSON,
		"error_message": "",
		"cost":          settlement.Cost,
	}
	// 见 imageTaskPersistTimeout：结果必须落库，不跟着整轮预算一起取消。
	persistCtx, persistCancel := context.WithTimeout(context.Background(), imageTaskPersistTimeout)
	defer persistCancel()
	quotaHandled, quotaChanged, quotaErr := op.UserQuotaImageTaskFinish(persistCtx, task, model.ImageTaskStatusCompleted, updates, settlement.Cost)
	if quotaHandled || quotaErr != nil {
		if quotaErr != nil {
			log.Errorf("image task poll: quota settlement for task %s failed: %v", task.TaskID, quotaErr)
			return
		}
		op.ImageTaskReservationRelease(task.TaskID)
		if quotaChanged {
			taskLog.SetSettlement(settlement)
			taskLog.Finish(true, statusCode, relay.ImageTaskResultLogPayload(resultJSON), "")
		}
		return
	}
	// 没有配额收据（未启用用户配额策略的部署 = 绝大多数）：终态 CAS 与差额结算在**同
	// 一个事务**里。不是"先 CAS 再动钱"（进程在两步之间挂掉，任务已 completed、差额永远
	// 没落地），也不是"先动钱再 CAS"（CAS 输掉就重复结算）。
	advanced, settleErr := op.ImageTaskCompleteSettled(persistCtx, task, updates, settlement.Cost, settlement.Delta)
	if settleErr != nil {
		// 事务整体回滚：状态还是 processing、钱一分没动，下一轮执行器会重来。
		log.Errorf("image task poll: settle task %s (delta %.6f) failed: %v", task.TaskID, settlement.Delta, settleErr)
		return
	}
	if !advanced {
		// 别的写者（过期清扫）赢了，或者这一行已经不是 processing。
		// 释放是幂等的，交出去不会有副作用。
		op.ImageTaskReservationRelease(task.TaskID)
		log.Warnf("image task poll: task %s was already advanced by another writer", task.TaskID)
		return
	}
	// 成功：差额已在上面那个事务里落地（按张计费按**实际交付张数**算，也会是退回；
	// 按 token 计费按上游用量算），这里只归还在途预留。
	op.ImageTaskReservationRelease(task.TaskID)
	taskLog.SetSettlement(settlement)
	// 日志只记形状（b64 换成字节数提示）：落库的 result_json 保留图字节，日志不复制。
	taskLog.Finish(true, statusCode, relay.ImageTaskResultLogPayload(resultJSON), "")
	log.Infof("image task poll: task %s completed (channel=%d, model=%s)", task.TaskID, task.ChannelID, task.Model)
}

// failImageTask 是失败路径的唯一入口：CAS 到 failed + 退款 + 归还预留。
//
// 「退款」和「释放预留」是两笔独立的账，必须分开做：
//   - 钱（Cost）是提交时真扣走的，失败要原路退回；
//   - 在途预留（UserCanRelay 那一份）是"这笔余额正在被一条任务占着"，任何终态都要还。
//
// 没有配额收据时，CAS 与退款在**同一个事务**里（op.ImageTaskFailSettled）：CAS 输掉
// 那一方一个字节都不写，赢了钱一定跟着退。旧写法是"CAS → 抢退款权（cost→0）→
// 再退钱"，抢到权之后挂掉就再也退不回去了（cost 已是 0，后头的重试抢不到权）。
//
// taskLog 为 nil（过期清扫没有执行上下文）时现建一条；statusCode 是上游状态码，没打上游为 0。
// 日志只在 CAS 赢了之后写：输掉的一方说明别的写者已收尾，它会写自己那一行。
func failImageTask(task model.ImageTask, reason string, taskLog *relay.ImageTaskLog, statusCode int) {
	reason = imageTaskRedactFailure(reason)
	// 终态 + 退款用脱离整轮预算的短时限（见 imageTaskPersistTimeout）：一次
	// "判死并退款"如果被预算取消掉，用户的钱就留在库里等下一次机会了。
	persistCtx, persistCancel := context.WithTimeout(context.Background(), imageTaskPersistTimeout)
	defer persistCancel()
	updates := map[string]any{
		"completed_at": time.Now().Unix(), "error_message": reason,
	}
	quotaHandled, quotaChanged, quotaErr := op.UserQuotaImageTaskFinish(persistCtx, task, model.ImageTaskStatusFailed, updates, 0)
	if quotaHandled || quotaErr != nil {
		if quotaErr != nil {
			log.Errorf("image task poll: quota refund for task %s failed: %v", task.TaskID, quotaErr)
			return
		}
		op.ImageTaskReservationRelease(task.TaskID)
		if quotaChanged {
			if taskLog == nil {
				taskLog = relay.NewImageTaskLog(task)
			}
			taskLog.Finish(false, statusCode, "", reason)
		}
		return
	}
	advanced, settleErr := op.ImageTaskFailSettled(persistCtx, task, updates, task.Cost)
	if settleErr != nil {
		// 事务整体回滚：行还是 processing、钱一分未动，下一轮（或过期清扫）会重来。
		log.Errorf("image task poll: terminal failure for task %s failed: %v", task.TaskID, settleErr)
		return
	}
	if !advanced {
		log.Debugf("image task poll: task %s was already advanced by another writer", task.TaskID)
		return
	}
	op.ImageTaskReservationRelease(task.TaskID)
	if taskLog == nil {
		taskLog = relay.NewImageTaskLog(task)
	}
	taskLog.Finish(false, statusCode, "", reason)
	log.Warnf("image task poll: task %s marked failure: %s", task.TaskID, reason)
}

// sweepExpiredImageTasks 把"到 expires_at 还没出结果"的任务标失败并退款。
//
// 为什么必须有这一步（而不是靠查询侧的 404 兜住）：客户端查到 404 就当任务没了，
// 但**钱还扣在库里**。不在这里收口，那笔预扣就永远退不回去了。
func sweepExpiredImageTasks(ctx context.Context) {
	now := time.Now().Unix()
	expired, err := op.ImageTaskListExpired(ctx, now, imageTaskPollExpiredLimit)
	if err != nil {
		log.Warnf("image task poll: list expired tasks failed: %v", err)
		return
	}
	for _, task := range expired {
		if ctx.Err() != nil {
			return
		}
		failImageTask(task, "task expired before completion", nil, 0)
	}
}

// imageTaskChannelKey 按 id 找回执行这条任务要用的 key。
//
// 刻意**不**用 channel.GetAvailableChannelKeys：它会把"冷却中/刚失败"的 key 过滤掉。
// 对选路是对的，对执行已经提交的任务是错的——冷却中的 key 在它眼里等同于
// "这把 key 没了"，会把一条本来能成功的任务直接判失败。
// 与 videoTaskChannelKey 同一条理由：这里只问"这把 key 还在不在、开没开"。
func imageTaskChannelKey(channel *model.Channel, keyID int) (channelKey string, found bool, enabled bool) {
	if channel == nil || keyID == 0 {
		return "", false, false
	}
	for _, key := range channel.Keys {
		if key.ID == keyID {
			return key.ChannelKey, true, key.Enabled
		}
	}
	return "", false, false
}

// imageTaskFailureLimit 限制落进 error_message 的原因长度（text 列，但前端要显示）。
const imageTaskFailureLimit = 512

// imageTaskRedactFailure 收口失败原因：截断 + 去掉可能的换行噪声。
//
// 【红线】这里只会收到上游错误摘要、状态码、网络错误串——**绝不**传入任务行上的
// RequestBody（含用户 prompt）。脱敏本身由 relay.upstreamBodySummary（xredact）做，
// 本函数只负责长度与形态，避免把一份超长上游错误页塞进前端。
func imageTaskRedactFailure(reason string) string {
	reason = strings.Join(strings.Fields(strings.TrimSpace(reason)), " ")
	if reason == "" {
		return "image generation failed"
	}
	if len(reason) > imageTaskFailureLimit {
		reason = reason[:imageTaskFailureLimit] + "…"
	}
	return reason
}
