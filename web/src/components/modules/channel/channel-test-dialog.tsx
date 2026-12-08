'use client';

import { useEffect, useMemo, useState } from 'react';
import { Fingerprint, Loader2, Lock, Play, RotateCw } from 'lucide-react';
import { ChannelType, type Channel } from '@/api/endpoints/channel';
import { useChannelTestIdentity, useModelTest, type EndpointIdentity } from '@/api/endpoints/model';
import type { ApiError } from '@/api/types';
import { toast } from '@/components/common/Toast';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Dialog, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { cn } from '@/lib/utils';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import {
    DEFAULT_MODEL_TEST_TIMEOUT_SECONDS,
    MODEL_TEST_ENDPOINTS,
    MODEL_TEST_ENDPOINT_LABELS,
    channelTestIdentityFor,
    channelTestUpstreamPath,
    channelTypeForTestEndpoint,
    defaultModelTestEndpointForChannel,
    findChannelTestEndpointMismatches,
    isImageTestEndpoint,
    isNonStreamOnlyTestEndpoint,
    isStreamImageTestEndpoint,
    makeModelTestPrompt,
    modelTestEndpointsForChannel,
    planChannelTestJobs,
    sanitizeChannelTestError,
    shouldForceChannelTestStream,
    type ModelTestEndpoint,
} from '@/lib/channel-test';
import { getSelectedChannelModels } from './channel-utils';
import {
    SHAPE_CLASS,
    SHAPE_LABEL,
    classifyError,
    renderChannelTestResultTable,
    renderChannelTestSummaryTable,
    streamNoticeNames,
    type CellResult,
    type CellSummary,
} from './channel-test-results';

const MAX_REPEAT = 500;

const pillClass = (selected: boolean) =>
    cn(
        'nodrag rounded-full border px-2 py-1 text-xs font-medium transition-colors',
        selected
            ? 'border-primary/50 bg-primary/15 text-primary'
            : 'border-border/70 bg-background/60 text-muted-foreground hover:bg-muted',
    );

// 模型胶囊里是**长单 token**（vendor/verylongprefix…/omni-moderation-latest）：flex-wrap
// 只能把整颗按钮换行、断不了词，所以模型按钮单独补上宽度上限 + 可断词 + 左对齐，
// 保证 390px 下不溢出也不裁字；端点胶囊是短英文标签，保持原样。
const modelPillClass = (selected: boolean) =>
    cn(pillClass(selected), 'min-w-0 max-w-full whitespace-normal break-all text-left');

function apiErrorMessage(error: unknown): string | undefined {
    return (error as ApiError | undefined)?.message;
}

function AdvancedChannelTestDialog({
    channel,
    open,
    onOpenChange,
}: {
    channel: Channel;
    open: boolean;
    onOpenChange: (open: boolean) => void;
}) {
    const modelTest = useModelTest();
    const allModels = useMemo(() => getSelectedChannelModels(channel), [channel]);
    const defaultEndpoint = defaultModelTestEndpointForChannel(channel.type);

    const [endpoints, setEndpoints] = useState<Set<ModelTestEndpoint>>(() => new Set<ModelTestEndpoint>([defaultEndpoint]));
    const [models, setModels] = useState<Set<string>>(() => new Set(allModels.slice(0, 1)));
    const [streamTest, setStreamTest] = useState(true);
    const [imageSize, setImageSize] = useState('default');
    const [imageQuality, setImageQuality] = useState('default');
    const [filter, setFilter] = useState('');
    const [results, setResults] = useState<Record<string, CellResult>>({});
    const [summaries, setSummaries] = useState<Record<string, CellSummary>>({});
    // 输入用字符串态，允许编辑中清空/半截；repeat 是派生的钳位值（供逻辑/展示用）。
    // 直接对数字态 value 钳位会在清空那一刻把 99 吃回 1（用户实测到的坑）。
    const [repeatInput, setRepeatInput] = useState('1');
    const repeat = Math.max(1, Math.min(MAX_REPEAT, Math.floor(Number(repeatInput)) || 1));
    const [testing, setTesting] = useState(false);
    const identityQuery = useChannelTestIdentity(channel.id, open);

    // 🔴 Scheme A（对齐 reference/repos/new-api-learning/controller/channel-test.go:150-181）：
    // 人选的端点就是被测对象。计划就是「选中端点 × 选中模型」的诚实乘积，绝不按模型名换掉
    // 任何一个选中的端点。专用模型与对话端点不匹配时只在运行键上方**提示**，并在那里给一颗
    // 显式切换按钮——点它才改选择，不点就照原样发。
    const plan = useMemo(
        () => planChannelTestJobs([...endpoints], [...models], channel.type),
        [endpoints, models, channel.type],
    );

    // 真会发请求的端点 = 当前勾选集合（不再有「推断出来、偷偷替掉勾选」的端点）。
    const selectedEndpoints = useMemo(() => [...endpoints], [endpoints]);
    // 仅用于提示：哪些被选中的模型名自带专用端点，却仍会被发到对话端点上。
    const mismatches = useMemo(
        () => findChannelTestEndpointMismatches(selectedEndpoints, [...models]),
        [selectedEndpoints, models],
    );

    const modelsSignature = `${channel.id}:${allModels.join('\0')}`;

    // The dialog stays mounted per channel card, so `models` keeps whatever was selected
    // the first time it initialised. After an edit removes models from the channel, that
    // stale selection would still be listed (and tested) here. Re-sync whenever the dialog
    // opens or the channel's model list changes: drop names the channel no longer offers,
    // fall back to the first available model if nothing valid is left, and clean up stale
    // entries from filter, results, and summaries.
    useEffect(() => {
        if (!open) {
            return;
        }
        const availableModels = new Set(allModels);
        setModels((previouslySelected) => {
            const stillValid = new Set([...previouslySelected].filter((name) => availableModels.has(name)));
            const next = stillValid.size > 0 ? stillValid : new Set(allModels.slice(0, 1));
            if (next.size === previouslySelected.size && [...next].every((m) => previouslySelected.has(m))) {
                return previouslySelected;
            }
            return next;
        });
        setFilter((prevFilter) => {
            const trimmed = prevFilter.trim().toLowerCase();
            if (trimmed && !allModels.some((m) => m.toLowerCase().includes(trimmed))) {
                return '';
            }
            return prevFilter;
        });
        setResults((prev) => {
            let changed = false;
            const next: Record<string, CellResult> = {};
            for (const [k, v] of Object.entries(prev)) {
                const sepIndex = k.indexOf('|');
                const modelName = sepIndex >= 0 ? k.slice(sepIndex + 1) : k;
                if (availableModels.has(modelName)) {
                    next[k] = v;
                } else {
                    changed = true;
                }
            }
            return changed ? next : prev;
        });
        setSummaries((prev) => {
            let changed = false;
            const next: Record<string, CellSummary> = {};
            for (const [k, v] of Object.entries(prev)) {
                const sepIndex = k.indexOf('|');
                const modelName = sepIndex >= 0 ? k.slice(sepIndex + 1) : k;
                if (availableModels.has(modelName)) {
                    next[k] = v;
                } else {
                    changed = true;
                }
            }
            return changed ? next : prev;
        });
    }, [open, modelsSignature]); // eslint-disable-line react-hooks/exhaustive-deps

    // 流式锁 / streamFor 的唯一来源：逐端点算，不整批套一个渠道级值。
    //
    // 为什么：图片端点后端写死非流式（image_channel.go:112 `stream := false`，不读
    // request.Stream；UA 走 relay/images.go:1012 的 genericUAForChannel），嵌入 / 审查 /
    // 决策端点同样只回一份完整响应，而 responses / claude 端点恒流式。"多个端点
    // 混测"时几种结论并存，整批套一个值必然有一格在撒谎。
    //
    // 判据的主语是 selectedEndpoints（= 当前勾选、也是真会发请求的端点）。🔴 绝不用
    // 「按模型名推断出来的端点」算锁：那会锁住一个用户根本未勾选的接口，而请求实际发到
    // 的是他勾的那个（Scheme A 不改路由）。
    const streamLock = useMemo(() => {
        const perEndpoint = new Map<ModelTestEndpoint, boolean>();
        for (const ep of selectedEndpoints) {
            // 不传 models：模型名从不锁流式（runner.go:911-914 显式 stream 优先）。
            perEndpoint.set(
                ep,
                shouldForceChannelTestStream({
                    endpoint: ep,
                    anthropicContext1M: channel.anthropic_context_1m,
                    channelType: channelTypeForTestEndpoint(channel.type, ep),
                    cloakMode: channel.cloak?.mode,
                }),
            );
        }
        const fixedStream: ModelTestEndpoint[] = [];
        const fixedNonStream: ModelTestEndpoint[] = [];
        const controllable: ModelTestEndpoint[] = [];
        for (const ep of selectedEndpoints) {
            // 流式出图是唯一"图片但真流式"的端点；其余专用非流接口（图片 / Embeddings /
            // 审查 / 决策，含别名）后端只发完整响应，连 stream=true 都不看，更不能当流式。
            if (isStreamImageTestEndpoint(ep)) fixedStream.push(ep);
            else if (isNonStreamOnlyTestEndpoint(ep)) fixedNonStream.push(ep);
            else if (perEndpoint.get(ep) === true) fixedStream.push(ep);
            else controllable.push(ep);
        }
        // 一个端点都算不出来时没有"逐端点"可算，开关外观沿用渠道级判据
        // （此时运行按钮本来就禁用）。
        const channelWideLock = shouldForceChannelTestStream({
            channelType: channel.type,
            cloakMode: channel.cloak?.mode,
            anthropicContext1M: channel.anthropic_context_1m,
        });
        // 开关能不能动：只有真存在可控端点时才可动；全固定流 / 全固定非流 / 固定流+非流
        // 混测（没有可控端点）都必须锁死。
        const switchLocked = selectedEndpoints.length === 0 ? channelWideLock : controllable.length === 0;
        // 锁死时 checked 必须诚实：至少有一个端点固定流式就显示开（混测里 responses /
        // claude 确实在流），纯非流则显示关。混测的具体分工写在下面说明里。
        const checkedWhenLocked = selectedEndpoints.length === 0 ? channelWideLock : fixedStream.length > 0;

        const notice = (() => {
            if (selectedEndpoints.length === 0) {
                return channelWideLock
                    ? '当前渠道出站恒流式，流式开关不可关闭'
                    : '（chat / gemini 真开真关；关掉后思考模型可能因非流超时，日志会如实标注）';
            }
            if (switchLocked) {
                if (fixedStream.length === 0) {
                    // 纯非流：图片 / Embeddings / 审查 / 决策。这里绝不提 chat / gemini 真开真关。
                    const hint = fixedNonStream.includes('openai_images_generations')
                        ? '；想测逐步出图请改选「Streaming Image Generation」'
                        : '';
                    return `${streamNoticeNames(fixedNonStream)}接口仅支持非流式返回，已自动关闭流式${hint}`;
                }
                if (fixedNonStream.length === 0) {
                    // 流式出图端点（单独选它时）：SSE 逐步出图，开关对它无效。
                    if (fixedStream.every((ep) => isStreamImageTestEndpoint(ep))) {
                        return '流式出图端点按 SSE 逐步出图，流式开关对它无效';
                    }
                    const hint = fixedStream.some((ep) => isStreamImageTestEndpoint(ep))
                        ? '；流式出图端点按 SSE 逐步出图'
                        : '';
                    return `${streamNoticeNames(fixedStream)} 恒流式返回，不能关闭${hint}`;
                }
                // 固定流 + 非流混测：两件事都要说清（没有可控端点，开关对它俩都不生效）。
                return `${streamNoticeNames(fixedStream)} 恒流式，专用非流接口（图片 / Embeddings / 审查 / 决策）自动非流式`;
            }
            const parts: string[] = [];
            if (fixedStream.length > 0) parts.push(`${streamNoticeNames(fixedStream)} 恒流式（不可关）`);
            if (fixedNonStream.length > 0) parts.push('专用非流接口（图片 / Embeddings / 审查 / 决策）自动非流式');
            // 只有真存在可控端点时才说“按此开关真开真关”，而且点名是哪些：纯非流 /
            // 锁死时说这句是假的，cloak=never 的 claude 也确实是可控的。
            parts.push(`可控端点（${streamNoticeNames(controllable)}）按此开关真开真关`);
            return `${parts.join('，')}；关掉后思考模型可能因非流超时，日志会如实标注`;
        })();

        return {
            // 这一端点实际该发的 stream 值（顺序即语义）：
            //   1. 流式出图，或 helper 判定强制流式 → true；
            //   2. 只可能非流式的专用端点（嵌入 / 审查 / 决策 / 非流图片）→ false；
            //   3. 其余听开关。
            streamFor: (endpoint: ModelTestEndpoint, preferred: boolean): boolean => {
                if (isStreamImageTestEndpoint(endpoint) || perEndpoint.get(endpoint) === true) return true;
                if (isNonStreamOnlyTestEndpoint(endpoint)) return false;
                return preferred;
            },
            switchLocked,
            checkedWhenLocked,
            notice,
            includesImage: selectedEndpoints.some((ep) => isImageTestEndpoint(ep)),
        };
    }, [channel.type, channel.cloak?.mode, channel.anthropic_context_1m, selectedEndpoints]);

    const filteredModels = useMemo(() => {
        const q = filter.trim().toLowerCase();
        return q ? allModels.filter((m) => m.toLowerCase().includes(q)) : allModels;
    }, [allModels, filter]);

    const allFilteredSelected = filteredModels.length > 0 && filteredModels.every((m) => models.has(m));
    const cellKey = (endpoint: ModelTestEndpoint, model: string) => `${endpoint}|${model}`;

    const toggleEndpoint = (endpoint: ModelTestEndpoint) =>
        setEndpoints((prev) => {
            const next = new Set(prev);
            if (next.has(endpoint)) next.delete(endpoint); else next.add(endpoint);
            return next;
        });
    const toggleModel = (model: string) =>
        setModels((prev) => {
            const next = new Set(prev);
            if (next.has(model)) next.delete(model); else next.add(model);
            return next;
        });
    const toggleAllModels = () =>
        setModels((prev) => {
            const next = new Set(prev);
            if (allFilteredSelected) filteredModels.forEach((m) => next.delete(m));
            else filteredModels.forEach((m) => next.add(m));
            return next;
        });

    const runTest = async () => {
        // 请求清单 = plan.jobs = 当前勾选的「端点 × 模型」诚实乘积（Scheme A：不按模型名
        // 换端点，也不偷偷多/少发任何一条）。
        const plannedJobs = plan.jobs;
        if (plannedJobs.length === 0) {
            toast.error('请至少选一个端点和一个模型');
            return;
        }
        const times = Math.max(1, Math.min(Math.floor(repeat) || 1, MAX_REPEAT));
        const summaryMode = times > 1;
        setTesting(true);

        if (summaryMode) {
            // 汇总模式：探针不逐条落审计日志（audit_log:false，治刷屏），对话框看成功率 + 失败分类。
            setResults({});
            setSummaries(() => {
                const next: Record<string, CellSummary> = {};
                for (const job of plannedJobs)
                    next[cellKey(job.endpoint, job.model)] = { total: times, done: 0, ok: 0, capacity: 0, timeout: 0, other: 0, msSum: 0 };
                return next;
            });
        } else {
            setSummaries({});
            setResults(() => {
                const next: Record<string, CellResult> = {};
                for (const job of plannedJobs) next[cellKey(job.endpoint, job.model)] = { status: 'testing' };
                return next;
            });
        }

        // 每个「端点 × 模型」各发一个独立单模型请求（重复模式下发 times 次），谁先测完谁先填
        // 那一格；慢模型不卡快模型。后端逐模型 fan-out，故上游请求数 = plan.jobs.length × times。
        const bump = (endpoint: ModelTestEndpoint, model: string, ok: boolean, ms: number, err?: string) =>
            setSummaries((prev) => {
                const cur = prev[cellKey(endpoint, model)];
                if (!cur) return prev;
                const c: CellSummary = { ...cur, done: cur.done + 1 };
                if (ok) { c.ok += 1; c.msSum += ms || 0; }
                else {
                    const kind = classifyError(err);
                    c[kind] += 1;
                    // 每类各留一条报错原文（治"只看到计数、看不到 76 满 / 23 其它各错在哪"）。
                    const clean = err && err.trim() ? sanitizeChannelTestError(err.trim()) : '';
                    if (clean) {
                        if (kind === 'capacity' && !c.capacityError) c.capacityError = clean;
                        else if (kind === 'timeout' && !c.timeoutError) c.timeoutError = clean;
                        else if (kind === 'other' && !c.otherError) c.otherError = clean;
                    }
                }
                return { ...prev, [cellKey(endpoint, model)]: c };
            });

        const jobs: Array<() => Promise<void>> = [];
        // 只按计划发：计划就是「勾选端点 × 勾选模型」，没有任何改写。
        for (const { endpoint, model } of plannedJobs) {
            const prompt = makeModelTestPrompt(endpoint);
            const runOnce = async () => {
                try {
                    const data = await modelTest.mutateAsync({
                        models: [model],
                        channel_id: channel.id,
                        test_upstream_endpoint: true,
                        endpoint,
                        prompt,
                        ...(isImageTestEndpoint(endpoint) && imageSize !== 'default' ? { size: imageSize } : {}),
                        ...(isImageTestEndpoint(endpoint) && imageQuality !== 'default' ? { quality: imageQuality } : {}),
                        stream: streamLock.streamFor(endpoint, streamTest),
                        timeout_seconds: DEFAULT_MODEL_TEST_TIMEOUT_SECONDS,
                        audit_log: !summaryMode,
                    });
                    const r = data.results?.[0];
                    if (summaryMode) {
                        bump(endpoint, model, !!r?.success, r?.duration_ms || 0, r?.error);
                    } else {
                        setResults((prev) => ({
                            ...prev,
                            [cellKey(endpoint, model)]: r
                                ? {
                                    status: r.success ? 'success' : 'error',
                                    ms: r.duration_ms,
                                    error: r.error ? sanitizeChannelTestError(r.error) : undefined,
                                    upstream_path: channelTestUpstreamPath(r.upstream_path),
                                    response_preview: r.success && isImageTestEndpoint(endpoint) && r.response_preview ? sanitizeChannelTestError(r.response_preview) : undefined,
                                }
                                : { status: 'error', error: '无结果' },
                        }));
                    }
                } catch (error: unknown) {
                    const msg = sanitizeChannelTestError(apiErrorMessage(error) || '测试失败');
                    if (summaryMode) bump(endpoint, model, false, 0, msg);
                    else setResults((prev) => ({ ...prev, [cellKey(endpoint, model)]: { status: 'error', error: msg } }));
                }
            };
            for (let i = 0; i < times; i++) jobs.push(runOnce);
        }

        // 低并发 4 路 + 随机间隔：像真人一发一发挤进去，别像扫描器一次性把上游打爆。
        // 曾经只有 2 路，Claude 这类慢模型多选时整轮要等 ⌈N/2⌉×单发时长，太磨人。
        const LIMIT = 4;
        const sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));
        const paceMs = () => 250 + Math.floor(Math.random() * 450); // 250–700ms 抖动
        let cursor = 0;
        const workers = Array.from({ length: Math.min(LIMIT, jobs.length) }, async (_v, workerIndex) => {
            await sleep(workerIndex * paceMs()); // 两路错峰起步，不在同一瞬间齐发
            while (cursor < jobs.length) {
                const mine = cursor++;
                await jobs[mine]();
                if (cursor < jobs.length) await sleep(paceMs()); // 每发之间留间隔
            }
        });
        try {
            await Promise.all(workers);
            toast.success(summaryMode ? `测试完成 · ${times} 轮，见下方汇总` : '测试完成，详情见下表（也已写入日志）');
        } finally {
            setTesting(false);
        }
    };

    // 结果/汇总表如实显示**真正发过**的「端点 × 模型」：Scheme A 不改路由，所以每格就是
    // 用户勾的那个端点 + 那个模型。不按当前勾选过滤：跑完再取消勾选时把真实结果吞掉，
    // 等于让人看不见刚才发生过什么。顺序取渠道模型顺序（稳定），行内仍走同一套
    // 脱敏 / 实际路径处理。
    const resultRows = useMemo(() => {
        const rows: Array<{ endpoint: ModelTestEndpoint; model: string; result: CellResult }> = [];
        for (const e of MODEL_TEST_ENDPOINTS) {
            for (const m of allModels) {
                const result = results[cellKey(e.value, m)];
                if (result) rows.push({ endpoint: e.value, model: m, result });
            }
        }
        return rows;
    }, [allModels, results]);

    const summaryRows = useMemo(() => {
        const rows: Array<{ endpoint: ModelTestEndpoint; model: string; s: CellSummary }> = [];
        for (const e of MODEL_TEST_ENDPOINTS) {
            for (const m of allModels) {
                const s = summaries[cellKey(e.value, m)];
                if (s) rows.push({ endpoint: e.value, model: m, s });
            }
        }
        return rows;
    }, [allModels, summaries]);

    const identity = identityQuery.data;
    const selectedShapes = useMemo(() => {
        const kinds = new Set<'codex' | 'claude' | 'generic'>();
        // 身份只问 SSOT：channelTestIdentityFor 里已覆盖图片 / 审查 / 决策 / 嵌入（含别名）
        // 的「通用 UA」结论，这里再手写一遍只会多一处会漂的副本。
        // 依赖必须含 channel.type 与 cloak：身份是按渠道配置算的，
        // 只盯端点会在"同渠道换类型/换 shape"时沿用旧身份。
        for (const e of selectedEndpoints) kinds.add(channelTestIdentityFor(e, channelTypeForTestEndpoint(channel.type, e), channel.cloak));
        return kinds;
    }, [selectedEndpoints, channel.type, channel.cloak]);

    return (
        <Dialog open={open} onOpenChange={onOpenChange}>
            <DialogContent className="max-h-[90dvh] w-[calc(100vw-1rem)] max-w-3xl overflow-hidden rounded-3xl p-0">
                <DialogHeader className="border-b border-border/70 px-5 py-4">
                    <DialogTitle className="flex min-w-0 items-center gap-2">
                        <span className="shrink-0">测试渠道</span>
                        <span className="min-w-0 truncate font-mono text-sm text-muted-foreground">#{channel.id} · {channel.name}</span>
                    </DialogTitle>
                </DialogHeader>

                <div className="max-h-[74dvh] space-y-4 overflow-y-auto px-5 py-4">
                    {/* 端点多选 */}
                    <div className="space-y-1.5">
                        <div className="text-xs font-bold tracking-[0.14em] text-muted-foreground">测试接口（多选）</div>
                        <p className="text-xs text-muted-foreground">选择这次要访问的上游接口，不会修改渠道配置。</p>
                        <p className="text-xs text-muted-foreground">当前渠道类型：{MODEL_TEST_ENDPOINT_LABELS[defaultEndpoint]}</p>
                        <div className="flex flex-wrap gap-2">
                            {modelTestEndpointsForChannel(channel.type).map((e) => (
                                <button key={e.value} type="button" data-compact="true" className={pillClass(endpoints.has(e.value))} aria-pressed={endpoints.has(e.value)} disabled={testing} onClick={() => toggleEndpoint(e.value)}>
                                    {e.label}
                                </button>
                            ))}
                        </div>
                        {streamLock.includesImage && (
                            <p className="text-xs text-amber-700 dark:text-amber-400">会真实生成1张图片并消耗额度；当前只测生成，不测图片编辑。多模型或重复测试会按请求次数生成。</p>
                        )}
                        {channel.type === ChannelType.CustomOpenAIChat && (
                            <p className="text-xs text-muted-foreground">
                                Custom 用配置里的完整网址原样发送；选其它接口时走同源标准路径，不会改动渠道配置。
                                {streamLock.includesImage && '图片测试使用同源 /v1/images/generations。'}
                            </p>
                        )}
                        {/* 一句话说清该勾哪个接口：审查 / 决策 / 向量各有自己的端点。勾错只会在
                            上游被拒（运行键上方的提示会点名模型并提供一键改选），路由本身不改。 */}
                        <p className="min-w-0 break-words text-xs leading-snug text-muted-foreground">
                            提示：审查模型（omni-moderation-*）请选 OpenAI Moderation（/v1/moderations），决策模型请选 OpenAI Decisions（/v1/decisions），向量模型请选 Embeddings（/v1/embeddings）；测哪个接口由你勾选决定。
                        </p>
                    </div>

                    {/* 只读身份：使用渠道配置的 profile（按实际会发请求的端点算） */}
                    {selectedEndpoints.length > 0 && (
                        <div className="space-y-1.5">
                            <div className="flex flex-wrap items-center gap-2 text-xs font-bold tracking-[0.14em] text-muted-foreground">
                                <Fingerprint className="size-3.5" />身份 / SHAPE
                                <span className="inline-flex items-center gap-1 rounded-full bg-muted px-1.5 py-0.5 text-[10px] font-medium tracking-normal text-muted-foreground">
                                    <Lock className="size-2.5" />渠道真实 profile · 不可覆盖
                                </span>
                            </div>
                            <div className="space-y-1 rounded-xl border border-border/60 bg-muted/10 p-2">
                                {identityQuery.isLoading ? (
                                    <span className="text-xs text-muted-foreground">解析身份中…</span>
                                ) : identity ? (
                                    <>
                                        {(['codex', 'claude', 'generic'] as const)
                                            .filter((k) => selectedShapes.has(k))
                                            .map((k) => {
                                                const ep: EndpointIdentity = identity[k];
                                                return (
                                                    <div key={k} className="flex min-w-0 items-center gap-2">
                                                        <span className={cn('shrink-0 rounded px-1.5 py-0.5 font-mono text-[10px] font-semibold', SHAPE_CLASS[k])}>{SHAPE_LABEL[k]}</span>
                                                        <span className="min-w-0 flex-1 truncate font-mono text-[10.5px] text-muted-foreground" title={ep.detail ? `${ep.user_agent}\n${ep.detail}` : ep.user_agent}>
                                                            {ep.user_agent || '(默认)'}
                                                        </span>
                                                    </div>
                                                );
                                            })}
                                        <div className="pt-0.5 text-[10.5px] text-muted-foreground">
                                            使用渠道配置的上游身份{identity.profile_name && <> · profile <span className="font-mono text-foreground">{identity.profile_name}</span></>}；CLI 身份随所选接口变化
                                        </div>
                                    </>
                                ) : (
                                    <span className="text-xs text-muted-foreground">身份解析失败，测试仍按渠道真实 profile 进行</span>
                                )}
                            </div>
                        </div>
                    )}

                    {streamLock.includesImage && (
                        <div className="space-y-2">
                            <div className="grid grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0">
                            <div className="space-y-1">
                                <label htmlFor={`channel-test-size-${channel.id}`} className="text-xs text-muted-foreground">图片尺寸</label>
                                <Select value={imageSize} onValueChange={setImageSize} disabled={testing}>
                                    <SelectTrigger id={`channel-test-size-${channel.id}`} className="h-8 rounded-xl text-xs"><SelectValue /></SelectTrigger>
                                    <SelectContent>
                                        <SelectItem value="default">默认（1024 × 1024）</SelectItem>
                                        {['1024x1024', '1536x1024', '1024x1536', '1792x1024', '1024x1792'].map((value) => (
                                            <SelectItem key={value} value={value}>{value}</SelectItem>
                                        ))}
                                    </SelectContent>
                                </Select>
                            </div>
                            <div className="space-y-1">
                                <label htmlFor={`channel-test-quality-${channel.id}`} className="text-xs text-muted-foreground">分辨率 / 质量</label>
                                <Select value={imageQuality} onValueChange={setImageQuality} disabled={testing}>
                                    <SelectTrigger id={`channel-test-quality-${channel.id}`} className="h-8 rounded-xl text-xs"><SelectValue /></SelectTrigger>
                                    <SelectContent>
                                        <SelectItem value="default">上游默认（不指定）</SelectItem>
                                        {['1K', '2K', '4K', 'low', 'medium', 'high', 'standard', 'hd'].map((value) => (
                                            <SelectItem key={value} value={value}>{value}</SelectItem>
                                        ))}
                                    </SelectContent>
                                </Select>
                            </div>
                        </div>
                            <p className="text-xs text-muted-foreground">仅用于本次图片测试；不同模型支持的尺寸和质量可能不同。</p>
                        </div>
                    )}

                    {/* 流/非流 */}
                    <label className={cn('flex flex-wrap items-center gap-2 text-sm', streamLock.switchLocked ? 'cursor-not-allowed' : 'cursor-pointer')}>
                        <Switch
                            checked={streamLock.switchLocked ? streamLock.checkedWhenLocked : streamTest}
                            onCheckedChange={setStreamTest}
                            disabled={testing || streamLock.switchLocked}
                            className="sm:scale-90"
                        />
                        <span className="shrink-0 whitespace-nowrap">流式优先</span>
                        <span className="flex min-w-0 flex-1 items-start gap-1 text-xs text-muted-foreground">
                            {streamLock.switchLocked && <Lock className="mt-0.5 size-3 shrink-0" />}
                            <span className="min-w-0 break-words leading-snug">{streamLock.notice}</span>
                        </span>
                    </label>

                    {/* 模型多选 */}
                    <div className="space-y-1.5">
                        <div className="flex items-center justify-between gap-2">
                            <span className="text-xs font-bold tracking-[0.14em] text-muted-foreground">模型（{models.size}/{allModels.length}）</span>
                            <Button type="button" variant="outline" size="sm" data-compact="true" className="h-6 rounded-lg px-2 text-xs max-sm:min-h-0 max-sm:min-w-0" onClick={toggleAllModels} disabled={testing || filteredModels.length === 0}>
                                {allFilteredSelected ? '全不选' : '全选'}
                            </Button>
                        </div>
                        <Input value={filter} onChange={(event) => setFilter(event.target.value)} placeholder="过滤模型…" className="h-8 text-xs" />
                        <div className="flex max-h-40 flex-wrap gap-1.5 overflow-y-auto rounded-xl border border-border/60 bg-muted/10 p-2 max-sm:max-h-56">
                            {filteredModels.length === 0 ? (
                                <span className="p-2 text-xs text-muted-foreground">该渠道没有可测模型</span>
                            ) : (
                                filteredModels.map((m) => (
                                    <button key={m} type="button" data-compact="true" className={modelPillClass(models.has(m))} aria-pressed={models.has(m)} disabled={testing} onClick={() => toggleModel(m)}>
                                        {cleanOneMillionModelName(m)}
                                    </button>
                                ))
                            )}
                        </div>
                    </div>

                    {/* 重复次数 */}
                    <div className="flex flex-wrap items-center gap-2 text-sm">
                        <RotateCw className="size-4 shrink-0 text-muted-foreground" />
                        <span className="shrink-0 text-xs font-medium">重复次数</span>
                        <Input
                            type="number"
                            min={1}
                            max={MAX_REPEAT}
                            disabled={testing}
                            value={repeatInput}
                            onChange={(event) => setRepeatInput(event.target.value)}
                            onBlur={() => setRepeatInput(String(repeat))}
                            className="h-8 w-20 text-center text-xs"
                        />
                        <span className="text-xs text-muted-foreground">
                            {repeat > 1
                                ? `汇总模式：跑 ${repeat} 轮 · 共 ${plan.jobs.length * repeat} 次请求 · 不逐条写日志 · 看成功率`
                                : `默认 1 次（照常写日志）· 填 99 做容量/稳定性压测`}
                        </span>
                    </div>

                    {/* 专用模型与对话端点不匹配：只**提示**，不改路由（Scheme A）。列出的模型会在
                        当前勾选的对话接口上真的发出去，可能被上游拒——那是端点选错，不是渠道坏了。
                        一键切换按钮点下去才改选择；不点就按原样发。 */}
                    {mismatches.length > 0 && (
                        <div className="min-w-0 max-w-full break-words space-y-1.5 rounded-xl border border-amber-500/40 bg-amber-500/10 p-2 text-[11px] leading-snug text-amber-800 dark:text-amber-300">
                            <p className="min-w-0 max-w-full break-words font-semibold">下列专用模型仍会被发到当前对话接口，可能被上游拒绝（这不代表渠道坏了）</p>
                            {mismatches.map((mismatch) => (
                                <div key={mismatch.endpoint} className="min-w-0 max-w-full space-y-1">
                                    <ul className="min-w-0 max-w-full list-disc pl-4">
                                        {mismatch.models.map((model) => (
                                            <li key={model} className="min-w-0 max-w-full break-all font-mono">{cleanOneMillionModelName(model)}</li>
                                        ))}
                                    </ul>
                                    <p className="min-w-0 max-w-full break-words">
                                        它们的专用接口是 {MODEL_TEST_ENDPOINT_LABELS[mismatch.endpoint]}（<span className="break-all font-mono">{mismatch.path}</span>）。
                                    </p>
                                    {/* Button 基础样式带 overflow-hidden whitespace-nowrap 与固定高度：
                                        这里显式 h-auto + whitespace-normal + break-words，长端点名才不会把 390px 顶破。 */}
                                    <Button type="button" variant="outline" size="sm" data-compact="true" disabled={testing}
                                        className="h-auto min-w-0 max-w-full whitespace-normal break-words rounded-lg px-2 py-1 text-left text-[11px] leading-snug"
                                        onClick={() => {
                                            setEndpoints(new Set<ModelTestEndpoint>([mismatch.endpoint]));
                                            setModels(new Set<string>(mismatch.models));
                                        }}>
                                        改用 {MODEL_TEST_ENDPOINT_LABELS[mismatch.endpoint]} 测这 {mismatch.models.length} 个模型
                                    </Button>
                                </div>
                            ))}
                        </div>
                    )}

                    {/* 运行 */}
                    <Button type="button" className="w-full rounded-xl" onClick={runTest} disabled={testing || plan.jobs.length === 0}>
                        {testing ? <Loader2 className="size-4 animate-spin" /> : <Play className="size-4" />}
                        {/* 计数 = 勾选端点 × 勾选模型的真实组数（无自动匹配、无隐式去重）；
                            轮次仍单独标，×N 次请求的总数写在上面那行说明里（按钮不换行）。 */}
                        测试选中（{plan.jobs.length} 组端点×模型{repeat > 1 ? ` × ${repeat} 轮` : ''}）
                    </Button>

                    {/* 汇总结果（重复次数 > 1）与单次结果 */}
                    {renderChannelTestSummaryTable(summaryRows)}
                    {renderChannelTestResultTable(resultRows)}
                </div>
            </DialogContent>
        </Dialog>
    );
}

export function ChannelTestDialog({
    channel,
    open,
    onOpenChange,
}: {
    channel: Channel;
    open: boolean;
    onOpenChange: (open: boolean) => void;
}) {
    // 渠道卡片「测试」直接打开完整高级模型测试界面（保留原有全部能力、默认选择与渠道绑定），
    // 不再显示自动测试当前渠道的简化中转层，也不再显示「高级模型测试」二次入口按钮。
    return (
        <AdvancedChannelTestDialog key={`${channel.id}:${channel.type}`} channel={channel} open={open} onOpenChange={onOpenChange} />
    );
}
