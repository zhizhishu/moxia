'use client';

import { useEffect, useMemo, useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import { useChannelList } from '@/api/endpoints/channel';
import { type AuditProbeId, type ModelAuditResponse, useDriftPlan, useEnqueueDriftCheck, type DriftRepeats, useEnqueueAudit, useAuditPlans, useAuditBudget, useAuditJobs, useEnqueueHlwyCompare, useHlwyBaselines, useHlwyPlan, useRecompareHlwy, useSaveHlwyBaselineFromResult, type HlwySampleCount,
} from '@/api/endpoints/model-audit';
import { getSelectedChannelModels } from '@/components/modules/channel/channel-utils';
import { ACTIVE_PROBE_IDS, autoBaselineFor, groupModelsByProbes, requestsFor, totalRequests, type AuditPreset,
} from './v6';
import { matchHlwyBaseline } from './hlwy-match';
import { recentJobCounts } from './audit-summary-meta';
import { hlwyStartState } from './hlwy';
import { settingBool } from '@/lib/audit-budget';
import { useSettingList } from '@/api/endpoints/setting';

import { QUICK_IDS, FULL_IDS, type DisplayRow, type PageState } from './page-model';

// 渠道页芯片 → 检测页的一次性跳转信号：键名是两个页面之间的约定，写完就地清。
const AUDIT_OPEN_JOB_STORAGE_KEY = 'moxia.audit.openJob';
const AUDIT_OPEN_RESULT_STORAGE_KEY = 'moxia.audit.openResult';

/** 读 sessionStorage：没有 window（SSR）/ 隐私模式 / 存储被禁用都当「没有」，不抛错。 */
function readSessionValue(key: string): string | null {
    if (typeof window === 'undefined') return null;
    try {
        return window.sessionStorage.getItem(key);
    } catch {
        return null;
    }
}

/** 删掉用完的一次性信号：删不掉也无害（下次进页面再读一次）。 */
function removeSessionValues(keys: readonly string[]): void {
    if (typeof window === 'undefined') return;
    try {
        for (const key of keys) window.sessionStorage.removeItem(key);
    } catch {
        // 忽略。
    }
}

export function useAuditPageState() {
    const t = useTranslations('modelAudit');
    const { data: channelsData, isLoading } = useChannelList();
    // 后台队列入口：提交后立刻返回 job_id，进度与结果在「任务」里看。
    const enqueueAudit = useEnqueueAudit();
    const jobsQuery = useAuditJobs(50);
    const allJobs = jobsQuery.data;
    const taskCounts = recentJobCounts(allJobs, jobsQuery.isError === true);
    const budgetQuery = useAuditBudget();
    const budget = budgetQuery.isError ? undefined : budgetQuery.data;
    // 渠道筛选：默认全部。未启用渠道要能被选到（先测后启用是常见流程），
    // 但默认不抢启用渠道的位置。
    const [channelFilter, setChannelFilter] = useState<'all' | 'enabled' | 'disabled'>('all');
    // 渠道来源：**启用与否都收**，只收聊天协议（与 outbound.IsChatChannelType / PelicanTest 一致，排除决策/风控/嵌入专用渠道），启用的一律排在前面。
    const channels = useMemo(() => {
        const all = (channelsData ?? [])
            .map((item) => item.raw)
            .filter((item) => [0, 1, 2, 3, 6].includes(item.type));
        const enabled = all.filter((item) => item.enabled);
        const disabled = all.filter((item) => !item.enabled);
        return [...enabled, ...disabled];
    }, [channelsData]);
    const enabledChannels = useMemo(() => channels.filter((item) => item.enabled), [channels]);
    const visibleChannels = useMemo(() => {
        if (channelFilter === 'enabled') return enabledChannels;
        if (channelFilter === 'disabled') return channels.filter((item) => !item.enabled);
        return channels;
    }, [channels, enabledChannels, channelFilter]);

    // 顶部三栏：检测（左参数右结果）/ 任务（进度 + 记录）/ 鹈鹕测试。
    const [tab, setTab] = useState<'test' | 'tasks' | 'pelican'>('test');
    // null 仅用于首次加载；0 表示已失效，必须手动重选付费目标。
    const [channelId, setChannelId] = useState<number | null>(null);
    // 模型可以多选。null = 还没自己挑过（默认用这个渠道第一个模型）；
    // 数组 = 用户明确点过的，包括「全不选」的 [] —— 那是「一个都不测」，
    // 不能悄悄回退成第一个模型，否则用户以为没选、实际还是花了一次钱。
    const [modelPick, setModelPick] = useState<string[] | null>(null);
    const [preset, setPreset] = useState<AuditPreset>('quick');
    // 自定义里勾的检查项（连通会自动带上，不用勾）。
    const [selected, setSelected] = useState<AuditProbeId[]>(['token_delta', 'fingerprint']);
    const [pageState, setPageState] = useState<PageState>('idle');
    const [report, setReport] = useState<ModelAuditResponse | null>(null);
    const [errorText] = useState('');
    const [openRow, setOpenRow] = useState<DisplayRow | null>(null);
    // 数字习惯（hlwy 对照）：只在「自定义」里能勾。它换的是问题本身（同一题问 100/200 次），
    // 所以和探针分开记：提交时是另一种任务，一个模型一单。
    const [hlwyChecked, setHlwyChecked] = useState(false);
    // 手动选的对比基准；空 = 自动（同模型优先自录，没有用 hlwy 内置）。
    const [hlwyBaselineId, setHlwyBaselineId] = useState('');
    const [hlwySamples, setHlwySamples] = useState<HlwySampleCount>(100);
    const [hlwyPanelOpen, setHlwyPanelOpen] = useState(false);
    // 「再跑一轮」填回去的那个渠道 id：渠道被删以后，靠它把「现在选的已经不是那个渠道」说出口。
    const [rerunChannelId, setRerunChannelId] = useState<number | null>(null);
    // 换基准重算的结果：只在内存里预览，不覆盖存下来的原报告。
    const [recompare, setRecompare] = useState<{ baselineId: string; report: Record<string, unknown> } | null>(null);
    // 放到后台跑：检测本来就在服务器队列里跑，关页面不会停。不勾 = 提交后直接跳到「任务」看着它跑。
    const [background, setBackground] = useState(true);
    // 从「最近检测」点「报告」：跳到任务页并展开那一条。
    const [focusJobId, setFocusJobId] = useState<number | null>(null);
    const [submitting, setSubmitting] = useState(false);
    // 当前正在看的结果 id。用来丢掉「换了报告以后才回来」的重算响应。
    const reportResultIdRef = useRef<number | null>(null);
    const channel = visibleChannels.find((item) => item.id === (channelId ?? channels[0]?.id));
    const models = useMemo(
        () => (channel ? getSelectedChannelModels(channel) : []),
        [channel],
    );
    // 用户明确挑过的模型（可能为空）：只保留还在这个渠道上的，不让换渠道以后
    // 把别人的模型名带进来。
    const pickedModels = useMemo(
        () => (modelPick === null ? [] : modelPick.filter((name) => models.includes(name))),
        [modelPick, models],
    );
    // 真正要测的模型：自己挑过就只认挑过的（空就是空，不回退）；一次都没挑过
    // 才默认用这个渠道的第一个。
    const targetModels = useMemo(() => {
        if (modelPick !== null) return pickedModels;
        return models[0] ? [models[0]] : [];
    }, [modelPick, pickedModels, models]);
    /** 兼容旧调用点：给空数组等于「回到默认第一个」（换渠道走的就是这条）。 */
    const setModelNames = (next: string[]) => setModelPick(next.length === 0 ? null : next);
    /** 用户自己挑的（含「全不选」的 []）：绝不回退到第一个模型。 */
    const setModelNamesExplicit = (next: string[]) => setModelPick(next);
    const modelNames = modelPick ?? [];
    const activeModel = targetModels[0] ?? '';
    const driftOn = preset === 'drift';
    const [driftRepeats, setDriftRepeats] = useState<DriftRepeats>(1);
    const [wantLogprobs, setWantLogprobs] = useState(false);
    const [storedDrift, setStoredDrift] = useState<{ id: number; report: unknown } | null>(null);
    const enqueueDrift = useEnqueueDriftCheck();
    const driftPlanQuery = useDriftPlan({
        channelId: channel?.id ?? 0, model: activeModel, repeats: driftRepeats, wantLogprobs,
        enabled: driftOn && !!channel && targetModels.length === 1,
    });
    const driftPlan = driftPlanQuery.data ?? null;
    const driftPlanError = driftPlanQuery.error instanceof Error ? driftPlanQuery.error.message
        : driftPlanQuery.error ? String(driftPlanQuery.error) : '';
    const driftReason = !driftOn ? '' : !channel || targetModels.length !== 1 ? t('driftPage.oneModel')
        : driftPlanError || (driftPlanQuery.isFetching || !driftPlan ? t('driftPage.awaitPlan')
        : !driftPlan.enabled ? t('driftPage.disabled')
        : driftPlan.kind !== 'drift_check' || driftPlan.suite_id !== 'drift-fixed12-v1' ||
          driftPlan.questions !== 12 || driftPlan.repeats !== driftRepeats ||
          driftPlan.want_logprobs !== wantLogprobs || driftPlan.planned_calls !== driftRepeats * 12
          ? t('driftPage.planMismatch') : '');

    useEffect(() => {
        if (channelId === null && channel) {
            setChannelId(channel.id);
        } else if (!channel && !isLoading && (channelId || channelFilter !== 'all')) {
            setChannelId(0);
            setModelPick(null);
        }
    }, [channel, channelId, channelFilter, isLoading]);
    // 从渠道页芯片点过来：自动打开任务页。
    useEffect(() => {
        const job = readSessionValue(AUDIT_OPEN_JOB_STORAGE_KEY);
        if (!job) return;
        removeSessionValues([AUDIT_OPEN_JOB_STORAGE_KEY, AUDIT_OPEN_RESULT_STORAGE_KEY]);
        const id = Number(job);
        if (Number.isInteger(id) && id > 0) setFocusJobId(id);
        setTab('tasks');
        setPageState('idle');
    }, []);

    // 每个模型各自的计划（零请求）：多选时「约 N 次」按各自的计划加起来。
    const planQueries = useAuditPlans(channel?.id ?? 0, targetModels, !!channel && !driftOn);
    const planOf = (name: string) => planQueries[targetModels.indexOf(name)]?.data;

    /** 某一档要跑的检查项：quick=连通+差分，full 再加指纹，custom 只从这三项里选。 */
    const idsFor = (which: AuditPreset): AuditProbeId[] => {
        if (which === 'drift') return [];
        if (which === 'quick') return [...QUICK_IDS];
        if (which === 'full') return [...FULL_IDS];
        const picked = ACTIVE_PROBE_IDS.filter((id) => id !== 'liveness' && selected.includes(id));
        // 连通每次都带上：先确认通了，后面「没跑成」才说得清是谁的问题。
        // 只勾了数字习惯（独立模式）时这里为空：不发空 probes 的主动检测单。
        return picked.length > 0 ? ['liveness', ...picked] : [];
    };
    const quickReq = totalRequests(targetModels, planOf, () => idsFor('quick'));
    const fullReq = totalRequests(targetModels, planOf, () => idsFor('full'));
    const probeReq = totalRequests(targetModels, planOf, () => idsFor('custom'));
    const quickCount = idsFor('quick').length;
    const fullCount = idsFor('full').length;
    /** 自定义列表里每一行的请求数（按第一个模型的计划）。 */
    const rowReq = (ids: readonly AuditProbeId[]) => requestsFor(planOf(activeModel), ids);

    /* ---------------- 数字习惯（hlwy 基准对照） ---------------- */
    const hlwyOn = preset === 'custom' && hlwyChecked;
    const { data: hlwyCatalog } = useHlwyBaselines();
    const enqueueHlwy = useEnqueueHlwyCompare();
    const recompareHlwy = useRecompareHlwy();
    const saveHlwyBaseline = useSaveHlwyBaselineFromResult();
    const { data: hlwySettings } = useSettingList();
    const hlwyFlagEnabled = settingBool(
        hlwySettings?.find((item) => item.key === 'model_audit_hlwy_enabled')?.value,
        false,
    );
    const catalogEntries = hlwyCatalog?.baselines ?? [];
    // Use the configured outbound name only for comparison. Keep the request alias intact.
    const mapping = channel?.model_mapping;
    const upstreamFor = (name: string) => mapping && Object.prototype.hasOwnProperty.call(mapping, name)
        ? mapping[name] : undefined;
    const recommendation = matchHlwyBaseline(activeModel, upstreamFor(activeModel), catalogEntries);
    const autoBaseline = recommendation.matchKind === 'exact' ? recommendation.baseline : null;
    const selectedBaselineFor = (name: string) => hlwyBaselineId ||
        autoBaselineFor(name, catalogEntries, upstreamFor(name))?.id || '';
    const unmatched = hlwyOn && targetModels.find((name) => !selectedBaselineFor(name));
    // 计划和按钮看的是「第一个模型这一单」用哪份基准；多选时每个模型各自自动挑。
    const effectiveBaselineId = hlwyBaselineId || autoBaseline?.id || '';
    const hlwyPlanQuery = useHlwyPlan({
        channelId: channel?.id ?? 0,
        model: activeModel,
        samples: hlwySamples,
        baselineId: effectiveBaselineId,
        // 没勾数字习惯就不读：读一份不用的计划也是白多一次往返。
        enabled: hlwyOn,
    });
    const hlwyPlan = hlwyPlanQuery.data ?? null;
    const hlwyPlanError = hlwyPlanQuery.error
        ? hlwyPlanQuery.error instanceof Error
            ? hlwyPlanQuery.error.message
            : String(hlwyPlanQuery.error)
        : '';
    const hlwySelectedEntry = catalogEntries.find((entry) => entry.id === effectiveBaselineId) ?? null;
    // 「再跑一轮」把上一轮的渠道填回来，但那个渠道可能已经被删掉了：不悄悄换一个渠道花钱。
    const rerunChannelMissing =
        rerunChannelId !== null && channels.length > 0 && !channels.some((item) => item.id === rerunChannelId);
    const rerunChannelMissingReason = rerunChannelMissing
        ? `上一轮用的渠道（#${rerunChannelId}）已经不在渠道列表里了，请重新选一个渠道再提交`
        : '';
    const hlwyStart = hlwyStartState({
        hasTarget: !!channel && !!activeModel,
        channelMissing: rerunChannelMissingReason,
        baselineId: effectiveBaselineId,
        baselineUnavailable: hlwySelectedEntry?.unavailable === true,
        flagEnabled: hlwyFlagEnabled,
        plan: hlwyPlan,
        planError: hlwyPlanError,
        planLoading: hlwyPlanQuery.isLoading === true,
        pending: enqueueHlwy.isPending,
    });
    // 数字习惯每个模型一单，最多 hlwyPlan.max_calls 次（没读到计划就按采样次数估）。
    const hlwyReq = hlwyOn ? (hlwyPlan?.max_calls ?? hlwySamples) * targetModels.length : 0;
    const customReq = probeReq + hlwyReq;
    const totalReq = driftOn ? driftRepeats * 12 : preset === 'quick' ? quickReq : preset === 'full' ? fullReq : customReq;
    const probeGroups = groupModelsByProbes(targetModels, () => idsFor(preset));
    const nothingToRun = probeGroups.length === 0 && !hlwyOn && !driftOn;
    const startDisabled =
        submitting || enqueueAudit.isPending || (driftOn && (enqueueDrift.isPending || !!driftReason)) || !channel || targetModels.length === 0 || nothingToRun || !!unmatched || (hlwyOn && hlwyStart.disabled) || !!rerunChannelMissingReason;
    const startReason = rerunChannelMissingReason
        ? rerunChannelMissingReason
        : !channel
          ? '先选渠道'
          : targetModels.length === 0
            ? '先选要检测的模型'
            : driftReason ? driftReason : nothingToRun
              ? '至少勾一项检查'
              : hlwyOn && hlwyStart.disabled
                ? hlwyStart.reason
                : unmatched ? t('wave1.selectForModel', { model: unmatched }) : '';

    return { driftOn, driftRepeats, setDriftRepeats, wantLogprobs, setWantLogprobs, storedDrift, setStoredDrift, driftPlanQuery, driftPlan, driftPlanError, enqueueDrift, t, channelsData, isLoading, enqueueAudit, allJobs, taskCounts, budget, budgetError: budgetQuery.isError, channelFilter, setChannelFilter, channels, enabledChannels, visibleChannels, tab, setTab, channelId, setChannelId, modelNames, setModelNames, setModelNamesExplicit, preset, setPreset, selected, setSelected, pageState, setPageState, report, setReport, errorText, openRow, setOpenRow, hlwyChecked, setHlwyChecked, hlwyBaselineId, setHlwyBaselineId, hlwySamples, setHlwySamples, hlwyPanelOpen, setHlwyPanelOpen, rerunChannelId, setRerunChannelId, recompare, setRecompare, background, setBackground, focusJobId, setFocusJobId, submitting, setSubmitting, reportResultIdRef, channel, models, targetModels, activeModel, planQueries, planOf, idsFor, quickReq, fullReq, probeReq, quickCount, fullCount, rowReq, hlwyOn, hlwyCatalog, enqueueHlwy, recompareHlwy, saveHlwyBaseline, hlwySettings, hlwyFlagEnabled, catalogEntries, recommendation, autoBaseline, selectedBaselineFor, effectiveBaselineId, hlwyPlanQuery, hlwyPlan, hlwyPlanError, hlwySelectedEntry, rerunChannelMissing, rerunChannelMissingReason, hlwyStart, hlwyReq, customReq, totalReq, probeGroups, nothingToRun, startDisabled, startReason };
}
