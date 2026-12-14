package op

import (
	"context"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/safe"
	"github.com/zhizhishu/moxia/internal/utils/snowflake"
)

const relayLogMaxSize = 20

const relayLogMaxSizeNoDB = 100 // 当不保存到数据库时，允许更大的缓存用于实时查询

const bytesPerGB = 1024 * 1024 * 1024

// relayLogPendingMaxSize 是“保存到数据库”时待落库队列的上限。落库改成后台批量刷之后，
// 请求路径只往内存里塞，DB 卡死/变慢时队列会一直涨——封顶后丢最旧的并计数告警，
// 保证内存不被完整请求/响应 body 撑爆(宁可丢审计日志, 也不能拖垮转发)。
const relayLogPendingMaxSize = 500

// relayLogFlushBatchSize 是唤醒后台 flusher 的批量阈值；攒不够则由 relayLogFlushInterval
// 定时兜底，二者取先。
const relayLogFlushBatchSize = relayLogMaxSize

// relayLogFlushInterval 是后台 flusher 的定时兜底间隔(低流量时日志最多晚这么久落库)。
const relayLogFlushInterval = time.Second

// relayLogFlushTimeout 是单次后台批量落库的超时。
const relayLogFlushTimeout = 30 * time.Second

// relayLogDropWarnInterval 限制“落库跟不上、丢最旧”的告警频率：卡死时每请求都会丢一条，
// 不限频会把日志刷爆。
const relayLogDropWarnInterval = 10 * time.Second

// relayLogTwoPhaseMaxIDs bounds the id list of the two-phase severity-filtered read so the
// id IN(...) fetch stays well under SQLite's bound-parameter cap (999 on old builds, 32766 on
// 3.32+). Interactive log pages are small (page_size<=100 + in-memory cache); larger limits
// (export / deep pages) fall back to the single-query path.
const relayLogTwoPhaseMaxIDs = 900

// relayLogPendingByteBudget 是**待落库缓存队列**的 payload 字节预算（保守估值）。
//
// 它只管一件事：内存里的待落库队列（relayLogCache）不要被超大的请求/响应正文撞爆。
// 请勿读成“进程内存上限”或“全部在途日志总预算”：
//   - flush 在解锁之后还会持有一份快照（见 relayLogFlushToDB），同时可能存在两份；
//   - 快照本身也按同一预算截取，所以上界是 “≤预算 pending + ≤预算 held batch”；
//   - 真正的堆占用大于这里的估值（struct 头、slice 容量、字符串共享、GC 未回收），
//     这里不做精确 heap 计量。
//
// 为什么是 64 MiB：行数上限是 500 行，两列正文各自 1 MiB、出站体 128 KiB，
// 最坏行 ≈ 2.1 MiB ⇒ 500 行 ≈ 1 GiB。64 MiB / 500 = 131 KiB——只要行在这个水平以下，
// 字节预算就不会先于行数预算生效，**小行行为与以前完全一样**。
const relayLogPendingByteBudget = 64 << 20

// relayLogPendingRowOverhead 是单行固定元数据的一次性定额：约 30 个短字符串头、
// 几十个 int/float/bool、slice/map 头、GC 头部裕量。**有界的短列吃这个定额**；
// 无界的 string 与 slice 一律逐项计数（见 relayLogPendingBytesOf）。
// 取 2 KiB 是保守值：真正的短列合计不到 1 KiB，多算的部分当作安全余量。
const relayLogPendingRowOverhead = 2048

var relayLogCache = make([]model.RelayLog, 0, relayLogMaxSize)

var relayLogCacheLock sync.Mutex

// relayLogPendingBytes 是 relayLogCache 的保守 payload 字节估值，由 relayLogCacheLock 保护
// （不新增锁，所以入队/淘汰/清空/重算都在同一次临界区里完成，永不阻塞转发）。
// 不变量：>= 0，且每次变更后等于 §relayLogPendingBytesOf 对队列的累加
// （除接写 relayLogCache 的测试会通过 relayLogPendingBytesSyncLocked 重算对齐）。
var relayLogPendingBytes int64

var relayLogFlushLock sync.Mutex

// Protected by relayLogFlushLock; producer signals must not hot-loop a failed write.
var relayLogRetryAfter time.Time

var relayLogRetryError error

// relayLogFlushSignal 把“攒够一批了”从请求路径通知给后台 flusher。容量 1 + 非阻塞 send：
// 已有待处理信号时直接丢弃本次通知(flusher 醒来会把当时的整批一起刷)，
// 请求路径永远不会因为落库而阻塞。
var relayLogFlushSignal = make(chan struct{}, 1)

// relayLogFlusherOnce 保证后台 flusher 只启动一次：首次需要落库的写入时惰性启动，
// 未开启持久化的部署(以及单测)不会凭空多一个常驻协程。
var relayLogFlusherOnce sync.Once

// relayLogPendingDropped / relayLogDropWarnAt 由 relayLogCacheLock 保护：
// 累计丢弃条数与上次告警时间。
var relayLogPendingDropped int64

var relayLogDropWarnAt time.Time

// relayLogWriteFailures / relayLogLastWriteFailureAt 同样由 relayLogCacheLock 保护：
// 进程内累计落库失败次数与最近一次失败时间。没有这两个数，运维只能从“列表里少了一条”
// 反推落库出过事——而丢日志和“请求没发生”在界面上长得一模一样。
var relayLogWriteFailures int64

var relayLogLastWriteFailureAt int64

// RelayLogAdd 记录一条中继日志。开启持久化时只入内存队列 + 唤醒后台 flusher 批量落库,
// 请求路径上不再有同步 INSERT(整条请求/响应 body 的写入曾把 DB 锁串在转发路径上)。
// ctx 保留是为了调用方签名不变: 落库由后台协程用自己的 context 做, 不能用会被取消的请求 ctx。
func RelayLogAdd(ctx context.Context, relayLog model.RelayLog) error {
	enabled, err := SettingGetBool(model.SettingKeyRelayLogKeepEnabled)
	if err != nil {
		return err
	}
	if relayLog.ID == 0 {
		relayLog.ID = snowflake.GenerateID()
	}
	if relayLog.Time <= 0 {
		relayLog.Time = time.Now().Unix()
	}
	// 用户页「IP / 客户端」：只读这条日志已有的入站 IP / UA（纯内存，周期落库），
	// 不看日志保留开关——关了日志也要知道这个人从哪来、用什么客户端。
	UserAccessRecord(relayLog.UserID, relayLog.APIKeyID, relayLog.RequestIP, relayLog.RequestUserAgent, relayLog.Time)
	// 被动观察: 在 ID/Time 归一后、pending/SSE 之前对已脱敏副本做一次纯本地
	// 计算(纯函数, 无外部副作用, 失败以 not_applicable 表达, 不返回业务错误)。
	//
	// 受总开关控制。关掉时两样都不算: 连摘要也不写, 免得界面上出现"关了还有
	// 数据"的矛盾状态。读设置失败按"开"处理——被动检测零成本, 因为一次读配置
	// 抖动就静默停掉检测, 比多算一次更糟。
	if passiveProbeOn() {
		relayLog.PassiveSummary = computePassiveSummary(relayLog)
		// 后端来源证据: 同一个纯本地 pass 里按三源权重表打分（含缺失字段反证）。
		// 零额外请求，只用这条日志已有的 service_tier / cache TTL 拆分字段。
		// 空证据不落库：nil 明确表示"没证据"，比一个全零对象更诚实。
		if src := computePassiveSourceEvidence(relayLog); !src.Empty() {
			relayLog.PassiveSource = &src
		}
		// 被动探针: 同一次纯本地计算里顺带查"这条日志的硬事实对不对得上"(token 加减法、
		// 缓存是否超过输入、字符/token 比值、分词器口径)。零上游请求、只证伪不认证。
		// 失败请求与缺字段一律跳过——"算不出来"不能报成"算出来不对"。
		relayLog.PassiveProbes = computeRelayProbesForLog(relayLog)
	}
	// 桶在入队前就算好。落库时 BeforeCreate 会再算一次（备份导入等不经这里的
	// 路径也盖得住）；这里写上是为了内存里的副本和即将入库的行是同一个值。
	relayLog.Severity = model.ClassifyRelayLogSeverity(relayLog)
	// 输出完整性同理: 内存副本与落库行共用同一个值。OutputIncomplete 没有列
	// (gorm:"-"), attempts JSON 是它唯一的持久来源 (读回时由 AfterFind 重算)。
	relayLog.OutputIncomplete = model.RelayLogOutputIncomplete(relayLog.Attempts)
	// 可疑日志跟查：放在被动来源证据算好之后（要看 PassiveSource 的强/中线索）。
	// 抽检与跟查两道开关都明确开着才会派发，读开关失败一律按关（见 AuditFollowUpTrigger）；
	// 派发是异步的（safe.SafeGo），这里只做判断，不阻塞写日志，也不直接打上游。
	maybeTriggerAuditFollowUp(relayLog)

	if enabled {
		relayLogAddPending(relayLog)
		// 实时推送保持在 Add 当下就发, 不等落库(日志页/SSE 尾随看到的仍是即时的)
		safe.SafeGo("relay-log-notify", func() { notifySubscribers(relayLog) })
		// Telemetry caches are TTL-bounded (see model_telemetry_cache.go); pushing
		// invalidation here defeats the cache entirely under sustained traffic.
		return nil
	}

	relayLogCacheLock.Lock()
	// 不落库模式也计入同一份 payload 预算：它同样是内存里的一队列日志。
	if len(relayLogCache) == 0 && relayLogPendingBytes != 0 {
		relayLogPendingBytes = 0
	}
	relayLogCache = append(relayLogCache, relayLog)
	relayLogPendingBytes += relayLogPendingBytesOf(relayLog)
	if len(relayLogCache) >= relayLogMaxSizeNoDB || relayLogPendingBytes > relayLogPendingByteBudget {
		// 如果未启用日志保存，移除最旧的日志，保留最新的日志用于实时查询。
		// 重建底层数组而不是 reslice，避免数组持续引用旧日志的 Request/ResponseContent 导致内存无法回收。
		// 行数裁剪之后若仍超字节预算，helper 会继续从队头丢。
		relayLogTrimCacheLocked(relayLogMaxSizeNoDB / 2)
	}
	relayLogCacheLock.Unlock()
	safe.SafeGo("relay-log-notify", func() { notifySubscribers(relayLog) })
	return nil
}

// RelayLogQueueHealth 是日志落库队列的只读健康快照, 只回答一个问题: 日志系统自己
// 有没有积压或丢记录。没有它时, "日志里查不到"既可能是请求没发生、也可能是落库没跟上,
// 两种完全不同的结论在界面上长得一模一样。
//
// 计数是进程内的: 重启归零。刻意不做持久化——它描述的是"当前进程的落库状态",
// 重启后残留的历史数字反而会被误读成正在发生的故障。
type RelayLogQueueHealth struct {
	// PersistenceEnabled 为 false 表示这是主动设置(只在内存里留最近若干条), 不是故障。
	PersistenceEnabled bool `json:"persistence_enabled"`
	// PendingCount / PendingCapacity 是当前待落库条数与队列上限。
	PendingCount    int `json:"pending_count"`
	PendingCapacity int `json:"pending_capacity"`
	// DroppedTotal 是落库跟不上时被丢掉的条数(丢最旧), 只增不减。
	DroppedTotal int64 `json:"dropped_total"`
	// WriteFailureTotal / LastWriteFailureAt 是落库失败次数与最近失败时间(Unix 秒, 0 表示本次进程内没失败过)。
	WriteFailureTotal  int64 `json:"write_failure_total"`
	LastWriteFailureAt int64 `json:"last_write_failure_at"`
}

// RelayLogQueueHealthGet 读取上面的快照。只读内存计数, 不碰 DB、不触发落库,
// 因此可以在管理页随便轮询。
func RelayLogQueueHealthGet() (RelayLogQueueHealth, error) {
	enabled, err := SettingGetBool(model.SettingKeyRelayLogKeepEnabled)
	if err != nil {
		return RelayLogQueueHealth{}, err
	}

	relayLogCacheLock.Lock()
	health := RelayLogQueueHealth{
		PersistenceEnabled: enabled,
		PendingCount:       len(relayLogCache),
		DroppedTotal:       relayLogPendingDropped,
		WriteFailureTotal:  relayLogWriteFailures,
		LastWriteFailureAt: relayLogLastWriteFailureAt,
	}
	relayLogCacheLock.Unlock()

	// 关掉持久化时队列按 relayLogMaxSizeNoDB 走"只留最近几条"的裁剪, 上限不是待落库上限。
	if enabled {
		health.PendingCapacity = relayLogPendingMaxSize
	} else {
		health.PendingCapacity = relayLogMaxSizeNoDB
	}
	return health, nil
}
