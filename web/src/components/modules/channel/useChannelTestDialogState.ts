'use client';

import { useEffect, useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import type { Channel } from '@/api/endpoints/channel';
import { useChannelTestIdentity, useModelTest } from '@/api/endpoints/model';
import { toast } from '@/components/common/Toast';
import {
    DEFAULT_MODEL_TEST_TIMEOUT_SECONDS,
    MODEL_TEST_ENDPOINTS,
    channelTestIdentityFor,
    channelTestResponsePreview,
    channelTestUpstreamPath,
    channelTypeForTestEndpoint,
    defaultModelTestEndpointForChannel,
    findChannelTestEndpointMismatches,
    isImageTestEndpoint,
    isNonStreamOnlyTestEndpoint,
    isStreamImageTestEndpoint,
    makeModelTestPrompt,
    planChannelTestJobs,
    shouldForceChannelTestStream,
    type ModelTestEndpoint,
} from '@/lib/channel-test';
import { getSelectedChannelModels } from './channel-utils';
import { channelTestFailureText, classifyError, streamNoticeNames, type CellResult, type CellSummary } from './channel-test-results';

export const MAX_REPEAT = 500;

export function useChannelTestDialogState(channel: Channel, open: boolean) {
    const modelTest = useModelTest();
    const failure = channelTestFailureText(channel, useTranslations());
    const t = useTranslations('channel.form');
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
    const [keyChoice, setKeyChoice] = useState('auto');
    const [lastKeys, setLastKeys] = useState<number[]>([0]);
    const enabledKeys = channel.keys.filter(key => key.enabled && Number.isSafeInteger(key.id) && key.id > 0).map(key => key.id);
    const testKeys = keyChoice === 'auto' ? [0] : keyChoice === 'all' ? enabledKeys : enabledKeys.filter(id => String(id) === keyChoice);
    const keysValid = testKeys.length > 0 && new Set(testKeys).size === testKeys.length;
    const identityQuery = useChannelTestIdentity(channel.id, open);

    // 🔴 Scheme A（channel-test.go:150-181）：人选的端点就是被测对象，计划是「端点 × 模型」的
    // 诚实乘积，绝不按模型名换端点；错配只在运行键上方提示，点显式按钮才改选择。
    const plan = useMemo(
        () => planChannelTestJobs([...endpoints], [...models], channel.type),
        [endpoints, models, channel.type],
    );

    // 真会发请求的端点 = 当前勾选集合（不再有「推断出来、偷偷替掉勾选」的端点）。
    const selectedEndpoints = useMemo(() => [...endpoints], [endpoints]);
    // 仅用于提示：哪些被选中的模型名自带专用端点，却仍会被发到对话端点上。
    const mismatches = useMemo(
        () => findChannelTestEndpointMismatches(selectedEndpoints, [...models], channel.type),
        [selectedEndpoints, models, channel.type],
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
    const cellKey = (endpoint: ModelTestEndpoint, model: string, keyID: number) => `${keyID}:${endpoint}|${model}`;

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
        if (testing || !keysValid) return;
        const plannedJobs = plan.jobs.flatMap(job => testKeys.map(keyID => ({ ...job, keyID })));
        if (plannedJobs.length === 0) {
            toast.error('请至少选一个端点和一个模型');
            return;
        }
        const times = Math.max(1, Math.min(Math.floor(repeat) || 1, MAX_REPEAT));
        const summaryMode = times > 1;
        setLastKeys([...testKeys]);
        setTesting(true);

        if (summaryMode) {
            // 汇总模式：探针不逐条落审计日志（audit_log:false，治刷屏），对话框看成功率 + 失败分类。
            setResults({});
            setSummaries(() => {
                const next: Record<string, CellSummary> = {};
                for (const job of plannedJobs)
                    next[cellKey(job.endpoint, job.model, job.keyID)] = { total: times, done: 0, ok: 0, capacity: 0, timeout: 0, other: 0, msSum: 0 };
                return next;
            });
        } else {
            setSummaries({});
            setResults(() => {
                const next: Record<string, CellResult> = {};
                for (const job of plannedJobs) next[cellKey(job.endpoint, job.model, job.keyID)] = { status: 'testing' };
                return next;
            });
        }

        // 每个「端点 × 模型」各发一个独立单模型请求（重复模式下发 times 次），谁先测完谁先填
        // 那一格；慢模型不卡快模型。后端逐模型 fan-out，故上游请求数 = plan.jobs.length × times。
        const bump = (keyID: number, endpoint: ModelTestEndpoint, model: string, ok: boolean, ms: number, err?: string, detail?: string) =>
            setSummaries((prev) => {
                const cur = prev[cellKey(endpoint, model, keyID)];
                if (!cur) return prev;
                const c: CellSummary = { ...cur, done: cur.done + 1 };
                if (ok) { c.ok += 1; c.msSum += ms || 0; }
                else {
                    const kind = classifyError(err);
                    c[kind] += 1;
                    // 每类各留一条报错原文（治"只看到计数、看不到 76 满 / 23 其它各错在哪"）。
                    const clean = detail;
                    if (clean) {
                        if (kind === 'capacity' && !c.capacityError) c.capacityError = clean;
                        else if (kind === 'timeout' && !c.timeoutError) c.timeoutError = clean;
                        else if (kind === 'other' && !c.otherError) c.otherError = clean;
                    }
                }
                return { ...prev, [cellKey(endpoint, model, keyID)]: c };
            });

        const jobs: Array<() => Promise<void>> = [];
        // Run-local counts, not a stale React state snapshot from before the last worker.
        const counts = { passed: 0, failed: 0, skipped: 0, canceled: 0, withoutText: 0 };
        // 只按计划发：计划就是「勾选端点 × 勾选模型」，没有任何改写。
        for (const { endpoint, model, keyID } of plannedJobs) {
            const prompt = makeModelTestPrompt(endpoint);
            const runOnce = async () => {
                try {
                    const data = await modelTest.mutateAsync({
                        models: [model],
                        channel_id: channel.id,
                        ...(keyID > 0 ? { channel_key_id: keyID } : {}),
                        test_upstream_endpoint: true,
                        endpoint,
                        prompt,
                        ...(isImageTestEndpoint(endpoint) && imageSize !== 'default' ? { size: imageSize } : {}),
                        ...(isImageTestEndpoint(endpoint) && imageQuality !== 'default' ? { quality: imageQuality } : {}),
                        stream: streamLock.streamFor(endpoint, streamTest),
                        timeout_seconds: DEFAULT_MODEL_TEST_TIMEOUT_SECONDS,
                        audit_log: !summaryMode,
                    });
                    const reported = data.results?.[0];
                    const mismatched = reported?.success && keyID > 0 &&
                        (reported.channel_key_id !== keyID || (reported.channel_id != null && reported.channel_id !== channel.id));
                    const r = mismatched ? { ...reported, success: false, error: '未确认由指定渠道与 Key 完成，不能判为通过' } : reported;
                    if (r?.success) {
                        counts.passed++;
                        if (r.response_kind === 'tool_call' || r.response_kind === 'reasoning') counts.withoutText++;
                    } else if (r?.error_code === 'canceled') counts.canceled++;
                    else if (r?.attempts?.length && r.attempts.every((a) => a.status === 'skipped' || a.status === 'circuit_break')) counts.skipped++;
                    else counts.failed++;
                    const detail = r?.success ? undefined : failure.result(r);
                    if (summaryMode) {
                        bump(keyID, endpoint, model, !!r?.success, r?.duration_ms || 0, r?.error, detail);
                    } else {
                        setResults((prev) => ({
                            ...prev,
                            [cellKey(endpoint, model, keyID)]: r
                                ? {
                                    status: r.success ? 'success' : 'error',
                                    ms: r.duration_ms,
                                    error: detail,
                                    upstream_path: failure.clean(channelTestUpstreamPath(r.upstream_path)),
                                    // 只给图片 / 全部审计端点（Decisions / Moderations / SystemOne）；
                                    // 先脱敏再入 state，原始 preview 绝不落地。
                                    response_preview: r.success
                                        ? channelTestResponsePreview(endpoint, r.response_preview)
                                        : undefined,
                                }
                                : { status: 'error', error: detail },
                        }));
                    }
                } catch (error: unknown) {
                    const msg = failure.request(error);
                    if (error instanceof Error && error.name === 'AbortError') counts.canceled++;
                    else counts.failed++;
                    if (summaryMode) bump(keyID, endpoint, model, false, 0, error instanceof Error ? error.message : undefined, msg);
                    else setResults((prev) => ({ ...prev, [cellKey(endpoint, model, keyID)]: { status: 'error', error: msg } }));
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
            const summary = t('testBatchResult', counts);
            if (counts.passed === jobs.length && counts.withoutText === 0) toast.success(summary);
            else if (counts.failed === jobs.length) toast.error(summary);
            else toast.warning(summary);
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
            for (const m of allModels) for (const keyID of lastKeys) {
                const result = results[cellKey(e.value, m, keyID)];
                if (result) rows.push({ endpoint: e.value, model: keyID ? `Key #${keyID} · ${m}` : m, result });
            }
        }
        return rows;
    }, [allModels, results, lastKeys]);

    const summaryRows = useMemo(() => {
        const rows: Array<{ endpoint: ModelTestEndpoint; model: string; s: CellSummary }> = [];
        for (const e of MODEL_TEST_ENDPOINTS) {
            for (const m of allModels) for (const keyID of lastKeys) {
                const s = summaries[cellKey(e.value, m, keyID)];
                if (s) rows.push({ endpoint: e.value, model: keyID ? `Key #${keyID} · ${m}` : m, s });
            }
        }
        return rows;
    }, [allModels, summaries, lastKeys]);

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

    return {
        defaultEndpoint, endpoints, setEndpoints, selectedEndpoints, toggleEndpoint,
        allModels, models, setModels, filteredModels, allFilteredSelected, toggleModel, toggleAllModels,
        filter, setFilter, streamLock, streamTest, setStreamTest,
        imageSize, setImageSize, imageQuality, setImageQuality,
        identityQuery, identity, selectedShapes, repeatInput, setRepeatInput, repeat,
        mismatches, plan, testing, runTest, summaryRows, resultRows,
        enabledKeys, keyChoice, setKeyChoice, keysValid, testKeys,
    };
}
