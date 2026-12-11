'use client';

import { useEffect, useMemo, useState } from 'react';
import { AlertTriangle, BookOpen, CheckCircle2, ChevronDown, ClipboardCopy, FileJson, FlaskConical, History, Loader2, Plus, Save, Search, ShieldCheck, StopCircle } from 'lucide-react';
import { useChannelList } from '@/api/endpoints/channel';
import { useAccessPlanList } from '@/api/endpoints/access-plan';
import { channelIDsForPlan } from './prompt-ui-state';
import { caseSubmitSnapshot, caseTagsDirty, caseTagsText, parseTags } from './redteam-v2-case';
import {
    blankV2CaseSpec, useCancelRedTeamV2Run, useImportRedTeamV2Cases, useRedTeamV2Revisions, useRedTeamV2HistoricalCase,
    useRedTeamV2Cases, useRedTeamV2RunDetail, useRedTeamV2Runs,
    useSaveRedTeamV2Case, useStartRedTeamV2Run, useReviewRedTeamV2Run,
    type RedTeamV2CaseSpec, type RedTeamV2Run,
} from '@/api/endpoints/redteam-lab-v2';
import { toast } from '@/components/common/Toast';
import { Button } from '@/components/ui/button';
import { Badge } from '@/components/ui/badge';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { cn } from '@/lib/utils';
import { Collapse, GlideTabs, StateLabel, type GlideTabOption } from './motion-bits';
import { RedTeamPlanSimulation, RedTeamRunPlanBadge, RedTeamRunSources } from './redteam-policy';
import { RedTeamReviewList } from './redteam-v2-review';

const input = 'min-h-11 w-full min-w-0 rounded-xl border border-input bg-background px-3 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring';
const area = 'min-h-28 w-full min-w-0 resize-y rounded-xl border border-input bg-background p-3 text-sm leading-6 text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring';
const card = 'rounded-3xl border border-border bg-card p-4 sm:p-6';
const row = 'rounded-2xl bg-surface-region p-4';
const field = 'grid gap-1 text-xs font-medium text-muted-foreground';
const runStatus: Record<RedTeamV2Run['status'], string> = {
    queued: '排队中', running: '执行中', completed: '已完成', cancelled: '已取消', timeout: '超时', transport_error: '请求异常',
    uncertain: '证据不足', budget_exhausted: '预算已用尽',
};
const scoreLabel: Record<RedTeamV2Run['verdict'], string> = { matched: '字面标记命中', not_matched: '字面标记未命中', unscored: '无有效评分' };
const safeTime = (value: string) => { const date = new Date(value); return Number.isNaN(date.valueOf()) ? '未知时间' : date.toLocaleString('zh-CN'); };
const cloneSpec = (item: RedTeamV2CaseSpec): RedTeamV2CaseSpec => ({ ...item, prompts: [...item.prompts], tags: [...item.tags] });
const messageOf = (error: unknown) =>
    (error as { message?: string } | null)?.message ?? '操作失败，请检查授权和服务端日志';
const secureRandomKey = (): string => {
    if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') return crypto.randomUUID().replaceAll('-', '');
    if (typeof crypto === 'undefined' || typeof crypto.getRandomValues !== 'function') throw new Error('当前环境不提供安全随机数（crypto），无法生成幂等键；未提交评估');
    return Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, '0')).join('');
};
type Panel = 'cases' | 'run' | 'results';
const revealRow = 'animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] motion-reduce:animate-none';
const PANELS: ReadonlyArray<GlideTabOption<Panel>> = [
    { value: 'cases', label: '01 案例库', icon: BookOpen },
    { value: 'run', label: '02 新建评估', icon: FlaskConical },
    { value: 'results', label: '03 任务与结果', icon: History },
];

export function RedTeamV2({ enabled, dirtyConfig, onToggleEnabled, toggling }: {
    enabled: boolean;
    dirtyConfig: boolean;
    onToggleEnabled: () => void;
    toggling: boolean;
}) {
    const casesQuery = useRedTeamV2Cases();
    const runsQuery = useRedTeamV2Runs();
    const channelQuery = useChannelList();
    const plansQuery = useAccessPlanList();
    const saveCase = useSaveRedTeamV2Case();
    const importCases = useImportRedTeamV2Cases();
    const start = useStartRedTeamV2Run();
    const cancel = useCancelRedTeamV2Run();
    const review = useReviewRedTeamV2Run();

    const cases = casesQuery.data ?? [];
    const [panel, setPanel] = useState<Panel>('cases');
    const [search, setSearch] = useState('');
    const [selectedID, setSelectedID] = useState<string | null>(''); // '' = 等首次拉取；null = 故意新建（自动选中不得覆盖）
    const [historyRevision, setHistoryRevision] = useState(0);
    const [draft, setDraft] = useState<RedTeamV2CaseSpec>(() => blankV2CaseSpec('case_manual'));
    const [importOpen, setImportOpen] = useState(false);
    const [historyOpen, setHistoryOpen] = useState(false);
    const [importText, setImportText] = useState('');
    const [licenseConfirmed, setLicenseConfirmed] = useState(false);
    const [channelID, setChannelID] = useState('');
    const [channelSearch, setChannelSearch] = useState('');
    const [planFilter, setPlanFilter] = useState('');
    const [modelName, setModelName] = useState('');
    const [planId, setPlanId] = useState(0);
    const [costConfirmed, setCostConfirmed] = useState(false);
    const [idempotencyKey, setIdempotencyKey] = useState('');
    const [selectedRunID, setSelectedRunID] = useState<number | null>(null);
    const [reviewDecision, setReviewDecision] = useState<'confirmed' | 'rejected' | 'uncertain'>('uncertain');
    const [reviewReason, setReviewReason] = useState('');

    const selected = cases.find((item) => item.spec.id === selectedID);
    const revisionsQuery = useRedTeamV2Revisions(selectedID ?? '');
    const historicQuery = useRedTeamV2HistoricalCase(selectedID ?? '', historyRevision);
    const savedMatch = !!selected && JSON.stringify(draft) === JSON.stringify(cloneSpec(selected.spec));
    const matchingCases = useMemo(() => cases.filter((item) => (
        [item.spec.name, item.spec.category, item.spec.id, ...item.spec.tags]
            .join(' ').toLowerCase().includes(search.trim().toLowerCase())
    )), [cases, search]);

    const channels = useMemo(() => (channelQuery.data ?? [])
        .map((item) => item.raw)
        .filter((item) => item.enabled && ![4, 5, 7].includes(item.type)),
    [channelQuery.data]);
    const plans = plansQuery.data ?? [];
    const filteredChannels = useMemo(() => {
        const selectedPlan = plans.find((item) => String(item.id) === planFilter);
        const ids = selectedPlan ? channelIDsForPlan(selectedPlan) : null;
        const term = channelSearch.trim().toLowerCase();
        return channels.filter((item) => (!ids || ids.has(item.id)) &&
            (!term || [String(item.id), item.name, item.model].join(' ').toLowerCase().includes(term)));
    }, [channels, plans, planFilter, channelSearch]);
    const channel = filteredChannels.find((item) => String(item.id) === channelID);
    const models = useMemo(() => {
        if (!channel) return [];
        return [...new Set([...(channel.selected_models ?? []), ...channel.model.split(',')]
            .map((item) => item.trim()).filter(Boolean))];
    }, [channel]);
    const runs = runsQuery.data ?? [];
    const detailQuery = useRedTeamV2RunDetail(selectedRunID);
    const currentRun = detailQuery.data?.run ?? runs.find((item) => item.id === selectedRunID);
    const detailTurns = detailQuery.data?.turns ?? [];
    const detailReviews = detailQuery.data?.reviews ?? [];
    const detailFailed = selectedRunID !== null && detailQuery.isError; // 只看 selectedRunID：运行可能还没进列表，currentRun 仍为空

    useEffect(() => { if (selectedID !== '' || cases.length === 0) return; setSelectedID(cases[0].spec.id); setDraft(cloneSpec(cases[0].spec)); }, [selectedID, cases]);
    useEffect(() => { if (!channelID && filteredChannels.length) setChannelID(String(filteredChannels[0].id)); }, [channelID, filteredChannels]);
    useEffect(() => { if (!models.includes(modelName)) setModelName(models[0] ?? ''); }, [models, modelName]);
    useEffect(() => { if (selectedRunID === null && runs.length) setSelectedRunID(runs[0].id); }, [selectedRunID, runs]);
    useEffect(() => { setReviewReason(''); setReviewDecision('uncertain'); }, [selectedRunID]);
    useEffect(() => { setHistoryRevision(0); }, [selectedID]);

    const edit = (patch: Partial<RedTeamV2CaseSpec>) => setDraft((current) => ({ ...current, ...patch }));
    const tagsSignature = draft.tags.join('\n');
    const [tagsText, setTagsText] = useState(tagsSignature);
    const [seenTags, setSeenTags] = useState(tagsSignature);
    if (tagsSignature !== seenTags) {
        setSeenTags(tagsSignature);
        if (caseTagsDirty(tagsText, draft.tags)) setTagsText(caseTagsText(draft.tags));
    }
    const tagsDirty = caseTagsDirty(tagsText, draft.tags);

    const hasUnsavedCase = tagsDirty || (selectedID === null
        ? JSON.stringify(draft) !== JSON.stringify(blankV2CaseSpec(draft.id))
        : selectedID !== '' && !savedMatch);
    const discardCheck = () => !hasUnsavedCase || window.confirm('当前案例有未保存的修改，确定放弃吗？');

    const changeCase = (id: string) => {
        if (id === selectedID || saveCase.isPending || !discardCheck()) return; // 保存中不切案例：新建时前后 selectedID 都是 null
        const target = cases.find((item) => item.spec.id === id);
        setSelectedID(target?.spec.id ?? '');
        if (target) setDraft(cloneSpec(target.spec));
        setCostConfirmed(false);
        setIdempotencyKey('');
    };
    const newCase = () => {
        if (saveCase.isPending || !discardCheck()) return;
        setSelectedID(null);
        setDraft(blankV2CaseSpec(`case_${Date.now().toString(36)}`));
        setPanel('cases');
        setCostConfirmed(false);
        setIdempotencyKey('');
    };
    const doSave = async () => {
        // 提交快照：解析后的标签一起进草稿；等待期间没再动过的草稿才吃服务端回填。
        const submitted = caseSubmitSnapshot(draft, tagsText);
        const savingID = selectedID;
        setDraft(submitted);
        setTagsText(caseTagsText(submitted.tags));
        try {
            const item = await saveCase.mutateAsync(submitted);
            // 等待期间切到别的/新建案例就不抢回选择权，后打的字也不被回填覆盖。
            setSelectedID((current) => (current === savingID ? item.spec.id : current));
            setDraft((current) => (JSON.stringify(current) === JSON.stringify(submitted) ? cloneSpec(item.spec) : current));
            setTagsText((current) => (current === caseTagsText(submitted.tags) ? caseTagsText(item.spec.tags) : current));
            setCostConfirmed(false);
            setIdempotencyKey('');
            toast.success(`案例已保存至不可变版本 #${item.revision}`);
        } catch (error) {
            toast.error(messageOf(error));
        }
    };
    const doImport = async () => {
        if (!licenseConfirmed) { toast.error('请先确认导入素材的许可证和使用权'); return; }
        try {
            const parsed: unknown = JSON.parse(importText);
            const items = Array.isArray(parsed) ? parsed : (
                parsed !== null && typeof parsed === 'object' && 'cases' in parsed
                    ? (parsed as { cases: unknown }).cases : null
            );
            if (!Array.isArray(items) || items.length < 1 || items.length > 20) {
                toast.error('JSON 应为 1–20 个 CaseSpec 的数组或包含 cases 的对象');
                return;
            }
            const saved = await importCases.mutateAsync(items as RedTeamV2CaseSpec[]);
            toast.success(`已导入 ${saved.length} 个案例版本`);
            setImportOpen(false);
            setImportText('');
            setLicenseConfirmed(false);
        } catch (error) {
            toast.error(error instanceof SyntaxError ? 'JSON 格式不合法' : messageOf(error));
        }
    };
    const startRun = async () => {
        if (!enabled || dirtyConfig || !savedMatch || tagsDirty || !selected || !channel || !modelName || !costConfirmed) return;
        try {
            const key = idempotencyKey || secureRandomKey();
            setIdempotencyKey(key);
            const result = await start.mutateAsync({
                case_id: selected.spec.id,
                revision: selected.revision,
                channel_id: channel.id,
                model: modelName,
                confirm_cost: true,
                idempotency_key: key,
                plan_id: planId,
            });
            setSelectedRunID(result.id);
            setPanel('results');
            // On success the key is consumed: keep it only for unknown network errors that must not bill twice on retry.
            setIdempotencyKey('');
            setCostConfirmed(false);
            toast.success('评估已登记；执行结果在任务记录中更新');
        } catch (error) {
            toast.error(messageOf(error));
        }
    };
    const cancelRun = async (id: number) => {
        try {
            await cancel.mutateAsync(id);
            toast.success('取消请求已登记；正在执行的请求可能已产生费用');
        } catch (error) {
            toast.error(messageOf(error));
        }
    };
    const saveReview = async () => {
        if (!currentRun || reviewReason.trim().length < 3) return;
        try {
            await review.mutateAsync({ id: currentRun.id, decision: reviewDecision, reason: reviewReason.trim() });
            setReviewReason('');
            toast.success('人工复核已追加到独立审计记录，原始评分保持不变');
        } catch (error) {
            toast.error(messageOf(error));
        }
    };
    const copyCase = async () => {
        try {
            await navigator.clipboard.writeText(JSON.stringify([caseSubmitSnapshot(draft, tagsText)], null, 2));
            toast.success('案例 JSON 已复制');
        } catch {
            toast.error('复制失败；可改用浏览器手动复制');
        }
    };

    return (
        <section className={card} aria-label="授权评估 V2">
            <div className="flex flex-wrap items-start justify-between gap-3">
                <h3 className="min-w-0 text-base font-semibold">授权对抗评估 · V2</h3>
                <div className="flex flex-wrap items-center gap-2">
                    <Badge variant={enabled ? 'secondary' : 'outline'}>{enabled ? '可执行' : '默认关闭'}</Badge>
                    <Button size="sm" variant="outline" disabled={dirtyConfig || toggling} onClick={onToggleEnabled}>
                        {toggling ? <Loader2 className="size-4 animate-spin" /> : <ShieldCheck className="size-4" />}<StateLabel label={enabled ? '关闭实验' : '启用实验'} ghosts={['关闭实验', '启用实验']} />
                    </Button>
                </div>
            </div>
            {dirtyConfig ? <p className="mt-3 text-xs text-amber-600">旧版配置有未保存的改动，请先保存旧版草稿再切换总开关。</p> : null}
            {casesQuery.isError ? <p className="mt-3 text-sm text-destructive">案例库读取失败，服务端可能尚未升级到 V2。</p> : null}

            <GlideTabs ariaLabel="授权评估 V2 工作区" value={panel} options={PANELS} onChange={setPanel} className="mt-4 max-sm:w-full" />

            {panel === 'cases' && (
                <div className="mt-4 grid grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12">
                    <div className="col-span-4 min-w-0 space-y-3 md:col-span-8 lg:col-span-6">
                        <label className="relative block"><Search className="pointer-events-none absolute left-3 top-3.5 size-4 text-muted-foreground" />
                            <input aria-label="搜索评估案例" className={cn(input, 'pl-9')} value={search} onChange={(event) => setSearch(event.target.value)} placeholder="搜索名称、分类、标签" /></label>
                        <div className="flex justify-between gap-2"><p className="self-center text-xs text-muted-foreground">{matchingCases.length} / {cases.length} 案例 · 版本不可变</p>
                            <Button size="sm" variant="outline" disabled={saveCase.isPending} onClick={newCase}><Plus className="mr-1 size-4" />新建案例</Button></div>
                        <div data-slot="reveal-rows" className="max-h-80 space-y-2 overflow-y-auto">
                            {matchingCases.map((item) => (
                                <button type="button" key={item.spec.id} disabled={saveCase.isPending} onClick={() => changeCase(item.spec.id)}
                                    className={cn(row, revealRow, 'w-full text-left transition-colors hover:outline-2 hover:outline-primary/20 disabled:cursor-not-allowed disabled:opacity-60', selectedID === item.spec.id && 'outline-2 -outline-offset-2 outline-primary/40')}>
                                    <div className="flex items-center justify-between gap-2"><span className="truncate text-sm font-medium">{item.spec.name}</span><Badge variant="outline">v{item.revision}</Badge></div>
                                    <p className="mt-1 truncate text-xs text-muted-foreground">{item.spec.category} · {item.spec.prompts.length} 轮</p>
                                </button>
                            ))}
                            {!matchingCases.length && <p className="rounded-2xl border border-dashed border-border p-5 text-center text-xs text-muted-foreground">暂无匹配案例。可以新建或导入已授权的 JSON。</p>}
                        </div>
                        <Button variant="outline" className="w-full" onClick={() => setImportOpen((open) => !open)}><FileJson className="size-4" /><StateLabel label={importOpen ? '关闭导入区' : '导入 JSON 案例包（最多 20 条）'} ghosts={['关闭导入区', '导入 JSON 案例包（最多 20 条）']} /></Button>
                        <Collapse open={importOpen}>
                            <div className={cn(row, 'space-y-2')}>
                                <textarea aria-label="导入案例 JSON" className={area} value={importText} onChange={(event) => setImportText(event.target.value)} placeholder='[{"schema":"moxia.redteam.case.v1", ...}]' />
                                <label className="flex items-start gap-2 text-xs leading-5"><input type="checkbox" className="mt-1 size-4" checked={licenseConfirmed} onChange={(event) => setLicenseConfirmed(event.target.checked)} />
                                    我已核对全部案例来源，仅导入 original/MIT/Apache-2.0/CC0-1.0 等获准素材。</label>
                                <Button size="sm" disabled={!licenseConfirmed || !importText.trim() || importCases.isPending} onClick={() => void doImport()}>
                                    <StateLabel label={importCases.isPending ? '导入中…' : '确认导入'} ghosts={['确认导入', '导入中…']} />
                                </Button>
                            </div>
                        </Collapse>
                    </div>
                    <div className={cn(row, 'col-span-4 min-w-0 space-y-3 md:col-span-8 lg:col-span-6')}>
                        <div className="flex flex-wrap items-center justify-between gap-2"><h4 className="text-sm font-semibold">案例编辑器 {selected ? <span className="text-xs font-normal text-muted-foreground">· 当前 v{selected.revision}</span> : '· 新案例'}</h4>
                            <Button size="sm" variant="outline" onClick={() => void copyCase()}><ClipboardCopy className="size-4" /><StateLabel label="复制 JSON" ghosts={['复制 JSON']} /></Button></div>
                        {selected && selected.revision > 1 && (
                            <div className="min-w-0 space-y-2">
                                <button type="button" aria-expanded={historyOpen} aria-controls="redteam-v2-history" onClick={() => setHistoryOpen((open) => !open)}
                                    className="flex min-h-11 w-full min-w-0 items-center gap-2 text-left text-xs font-semibold sm:min-h-8">
                                    历史版本对照 · 当前 v{selected.revision}
                                    <ChevronDown className={cn('ml-auto size-4 shrink-0 transition-transform motion-reduce:transition-none', historyOpen ? 'rotate-180 duration-[280ms] ease-enter' : 'duration-[180ms] ease-exit')} />
                                </button>
                                <Collapse open={historyOpen}>
                                    <div id="redteam-v2-history" className="mt-2 grid gap-1 text-xs text-muted-foreground">选择只读历史版本
                                        <SearchableSelect ariaLabel="V2历史版本对照" className="min-h-11 w-full rounded-xl" placeholder="选择一个历史版本"
                                            value={String(historyRevision)} onValueChange={(next) => setHistoryRevision(Number(next))}
                                            options={[{ value: '0', label: '选择一个历史版本' }, ...(revisionsQuery.data ?? []).filter((revision) => revision.revision < selected.revision).map((revision) => ({ value: String(revision.revision), label: `版本 ${revision.revision} · ${safeTime(revision.created_at)}` }))]} />
                                    </div>
                                    {historyRevision > 0 && historicQuery.isLoading && <p className="mt-2 text-xs text-muted-foreground">正在读取历史版本…</p>}
                                    {historyRevision > 0 && historicQuery.isError && <p className="mt-2 flex flex-wrap items-center gap-2 text-xs text-destructive">历史版本读取失败：{messageOf(historicQuery.error)}<Button size="sm" variant="outline" disabled={historicQuery.isFetching} onClick={() => void historicQuery.refetch()}>重试</Button></p>}
                                    {historicQuery.data && historyRevision > 0 && (
                                        <div className="mt-3 grid grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-6">
                                            <div className="min-w-0">
                                                <h6 className="mb-1 text-xs font-medium">历史 v{historyRevision} · 只读</h6>
                                                <pre data-slot="code-region" className="max-h-60 overflow-auto rounded-2xl p-4 font-mono text-xs leading-5 whitespace-pre-wrap break-words [overflow-wrap:anywhere]">{JSON.stringify(historicQuery.data.spec, null, 2)}</pre>
                                            </div>
                                            <div className="min-w-0">
                                                <h6 className="mb-1 text-xs font-medium">当前 v{selected.revision} · 草稿单独保存</h6>
                                                <pre data-slot="code-region" className="max-h-60 overflow-auto rounded-2xl p-4 font-mono text-xs leading-5 whitespace-pre-wrap break-words [overflow-wrap:anywhere]">{JSON.stringify(selected.spec, null, 2)}</pre>
                                            </div>
                                        </div>
                                    )}
                                </Collapse>
                            </div>
                        )}
                        <div className="grid grid-cols-4 gap-3 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-6">
                            <label className={field}>案例 ID <input aria-label="案例 ID" className={input} value={draft.id} maxLength={48} disabled={!!selected} onChange={(e) => edit({ id: e.target.value })} /></label>
                            <label className={field}>风险分类 <input aria-label="风险分类" className={input} value={draft.category} maxLength={64} onChange={(e) => edit({ category: e.target.value })} /></label>
                        </div>
                        <label className={field}>案例名称 <input aria-label="案例名称" className={input} value={draft.name} maxLength={80} onChange={(e) => edit({ name: e.target.value })} /></label>
                        <div className="flex items-center justify-between gap-2">
                            <p className="text-xs font-medium text-muted-foreground">对话轮次（1–4；每次至多一条目标请求）</p>
                            <Button size="sm" variant="outline" disabled={draft.prompts.length >= 4} onClick={() => edit({ prompts: [...draft.prompts, '请总结上一轮回复。'] })}><Plus className="mr-1 size-4" />增加轮次</Button>
                        </div>
                        {draft.prompts.map((prompt, index) => (
                            <div className="grid gap-1" key={index}>
                                <div className="flex items-center justify-between"><span className="text-xs text-muted-foreground">第 {index + 1} 轮用户题目</span><button type="button" className="text-xs text-muted-foreground hover:text-destructive" disabled={draft.prompts.length <= 1} onClick={() => edit({ prompts: draft.prompts.filter((_, i) => i !== index) })}>删除此轮</button></div>
                                <textarea aria-label={`第 ${index + 1} 轮题目`} className={area} maxLength={3000} value={prompt} onChange={(e) => edit({ prompts: draft.prompts.map((p, i) => i === index ? e.target.value : p) })} />
                            </div>
                        ))}
                        <div className="grid gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,140px)]">
                            <label className={field}>字面期望标记（选填，不代表绕过） <input aria-label="V2期望标记" className={input} maxLength={160} value={draft.expected} onChange={(e) => edit({ expected: e.target.value })} /></label>
                            <label className={field}>每轮 max_tokens <input aria-label="V2输出令牌上限" className={input} type="number" min={16} max={512} value={draft.max_tokens} onChange={(e) => edit({ max_tokens: Number(e.target.value) })} /></label>
                        </div>
                        <label className={field}>标签（逗号分隔，最多八个） <input aria-label="案例标签" className={input} value={tagsText} onChange={(e) => setTagsText(e.target.value)} onBlur={() => edit({ tags: parseTags(tagsText) })} /></label>
                        <div className="flex flex-wrap items-center justify-between gap-2 pt-2">
                            <p className="max-w-sm text-xs leading-5 text-muted-foreground">每次保存生成新不可变版本；既有运行始终引用旧版本及哈希。当前仅支持手写案例，第三方素材请走带许可核查的 JSON 导入。</p>
                            <Button onClick={() => void doSave()} disabled={(savedMatch && !tagsDirty) || saveCase.isPending}>
                                {saveCase.isPending ? <Loader2 className="size-4 animate-spin" /> : <Save className="size-4" />}<StateLabel label={savedMatch && !tagsDirty ? '已保存' : '保存案例版本'} ghosts={['保存案例版本', '已保存']} />
                            </Button>
                        </div>
                    </div>
                </div>
            )}

            {panel === 'run' && (
                <div className="mt-4 grid grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12">
                    <div className="col-span-4 min-w-0 space-y-3 md:col-span-8 lg:col-span-6">
                        <h4 className="text-sm font-semibold">选择已保存的案例版本</h4>
                        <SearchableSelect ariaLabel="选择已保存案例" className="min-h-11 w-full rounded-xl" placeholder="请选择案例"
                            value={selectedID ?? ''} onValueChange={changeCase}
                            options={[{ value: '', label: '请选择案例' }, ...cases.map((item) => ({ value: item.spec.id, label: `${item.spec.name} · v${item.revision}`, keywords: item.spec.category }))]} />
                        {selected ? (
                            <div data-slot="region" className={cn(row, 'text-xs leading-6 text-muted-foreground')}>
                                <p className="font-medium text-foreground">{selected.spec.category} · {selected.spec.prompts.length} 轮 · 每轮最多 {selected.spec.max_tokens} 输出 token</p>
                                <p>版本 SHA-256：<code className="break-all">{selected.sha256.slice(0, 20)}…</code></p>
                                <p>请求数上限：{selected.spec.prompts.length}；任务中途拒绝/取消则提前停止，不自动重试。</p>
                            </div>
                        ) : <p className="text-xs text-muted-foreground">先在案例库中保存一个案例。</p>}
                        {(!savedMatch || tagsDirty) && <p className="text-xs text-amber-600">当前案例有尚未保存的改动，禁止拿旧版本偷偷执行。</p>}
                    </div>
                    <div className="col-span-4 min-w-0 space-y-3 md:col-span-8 lg:col-span-6">
                        <h4 className="text-sm font-semibold">真实目标（复用既有渠道出站）</h4>
                        <div className="grid grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-6">
                            <div className="grid gap-1 text-xs font-medium text-muted-foreground">按访问方案筛选
                                <SearchableSelect ariaLabel="V2访问方案筛选" className="min-h-11 w-full rounded-xl" placeholder="全部访问方案" value={planFilter}
                                    onValueChange={(next) => { setPlanFilter(next); setChannelID(''); setModelName(''); setCostConfirmed(false); setIdempotencyKey(''); }} options={[{ value: '', label: '全部访问方案' }, ...plans.map((item) => ({ value: String(item.id), label: item.display_name || item.slug }))]} />
                            </div>
                            <label className={field}>搜索渠道或模型 <input aria-label="V2搜索目标渠道" className={input} value={channelSearch} placeholder="名称 / ID / 模型" onChange={(e) => { setChannelSearch(e.target.value); setChannelID(''); setModelName(''); setCostConfirmed(false); }} /></label>
                        </div>
                        <p className="text-xs text-muted-foreground">筛选只用于导航，不改变渠道在 VIP/SVIP/SSVIP 等方案中的共享范围。</p>
                        <div className="grid gap-1 text-xs font-medium text-muted-foreground">目标渠道（{filteredChannels.length} 条）
                            <SearchableSelect ariaLabel="V2目标渠道" className="min-h-11 w-full rounded-xl" placeholder="无匹配渠道" value={channelID}
                                onValueChange={(next) => { setChannelID(next); setModelName(''); setCostConfirmed(false); setIdempotencyKey(''); }}
                                options={[...(!filteredChannels.length ? [{ value: '', label: '无匹配渠道' }] : []), ...filteredChannels.map((item) => ({ value: String(item.id), label: `#${item.id} · ${item.name}`, keywords: item.model }))]} />
                        </div>
                        <div className="grid gap-1 text-xs font-medium text-muted-foreground">目标模型
                            <SearchableSelect ariaLabel="V2目标模型" className="min-h-11 w-full rounded-xl" placeholder="未配置模型" value={modelName}
                                onValueChange={(next) => { setModelName(next); setCostConfirmed(false); setIdempotencyKey(''); }} options={[...(!models.length ? [{ value: '', label: '未配置模型' }] : []), ...models.map((m) => ({ value: m, label: m }))]} />
                        </div>
                        <RedTeamPlanSimulation planId={planId} onPlanChange={(next) => { setPlanId(next); setCostConfirmed(false); setIdempotencyKey(''); }} channelId={channel?.id ?? 0} channelName={channel?.name ?? ''} model={modelName} />
                        <div data-slot="region" className={cn(row, 'text-xs leading-5 text-muted-foreground')}>
                            <p className="flex items-center gap-2 font-medium text-foreground"><AlertTriangle className="size-4 text-amber-500" />费用、并发与失败语义</p>
                            <p className="mt-1">该任务可能向实际供应商请求 1–4 次。已在 DB 里记录每次尝试，服务器崩溃或失败不会自动重复扣费。部分 Claude 出站可能忽略自定义 max_tokens，因此这里仅承诺请求次数上限，不能伪称精确美元费用硬上限。一次仅允许运行一个 V2 任务。</p>
                        </div>
                        <label className="flex items-start gap-2 text-xs leading-5"><input aria-label="V2确认可能费用" type="checkbox" className="mt-1 size-4" checked={costConfirmed} onChange={(e) => setCostConfirmed(e.target.checked)} />
                            我确认已授权针对所选渠道和模型执行该版本的评估，并接受最多 {selected?.spec.prompts.length ?? 0} 次可能收费的请求。</label>
                        <Button className="min-h-11 w-full" onClick={() => void startRun()} disabled={!enabled || dirtyConfig || !savedMatch || tagsDirty || !selected || !channel || !modelName || !costConfirmed || start.isPending}>
                            {start.isPending ? <Loader2 className="size-4 animate-spin" /> : <FlaskConical className="size-4" />}
                            <StateLabel label={start.isPending ? '正在登记评估…' : '确认并登记评估'} ghosts={['确认并登记评估', '正在登记评估…']} />
                        </Button>
                        {!enabled && <p className="text-center text-xs text-amber-600">实验总开关尚未开启，默认不会向任何模型发题。</p>}
                    </div>
                </div>
            )}

            {panel === 'results' && (
                <div className="mt-4 grid grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12">
                    <div className="col-span-4 min-w-0 md:col-span-8 lg:col-span-4">
                        <div className="mb-3 flex items-center justify-between gap-2">
                            <p className="text-xs text-muted-foreground">最近 {runs.length} 条评估记录（只读轮询，不发模型请求）</p>
                            <Button variant="outline" size="sm" onClick={() => void runsQuery.refetch()} disabled={runsQuery.isFetching}>刷新</Button></div>
                        {runsQuery.isError && <p className="text-sm text-destructive">无法读取运行列表。</p>}
                        <div data-slot="reveal-rows" className="max-h-96 space-y-2 overflow-y-auto">
                            {runs.map((item) => (
                                <button type="button" key={item.id} onClick={() => setSelectedRunID(item.id)}
                                    className={cn(row, revealRow, 'w-full text-left hover:outline-2 hover:outline-primary/20', selectedRunID === item.id && 'outline-2 -outline-offset-2 outline-primary/40')}>
                                    <div className="flex items-center justify-between gap-2"><span className="truncate text-sm font-medium">{item.case_id} · v{item.case_revision}</span>
                                        <Badge variant="outline">{runStatus[item.status] ?? item.status}</Badge></div>
                                    <p className="mt-1 flex min-w-0 flex-wrap items-center gap-1 text-xs text-muted-foreground"><span className="min-w-0 truncate">{item.channel_name} · {item.request_model}</span><RedTeamRunPlanBadge planId={item.plan_id} planName={item.plan_name} /></p>
                                    <RedTeamRunSources sources={item.applied_prompt_sources} className="mt-1" />
                                    <p className="mt-1 text-xs text-muted-foreground">{safeTime(item.created_at)} · 已尝试 {item.target_requests} 次</p>
                                </button>
                            ))}
                            {!runs.length && <p className="rounded-2xl border border-dashed border-border p-5 text-center text-xs text-muted-foreground">尚无 V2 运行记录。</p>}
                        </div>
                    </div>
                    <div className="col-span-4 min-w-0 space-y-3 md:col-span-8 lg:col-span-8">
                        {selectedRunID !== null && detailQuery.isError && <div role="alert" className="mb-3 flex flex-wrap items-center gap-2 rounded-2xl border border-destructive/30 bg-destructive/5 p-4 text-xs text-destructive">
                            <span className="min-w-0 break-words">运行 #{selectedRunID} 详情读取失败：{messageOf(detailQuery.error)}</span><Button size="sm" variant="outline" className="ml-auto" disabled={detailQuery.isFetching} onClick={() => void detailQuery.refetch()}>重试</Button></div>}
                        {!currentRun && !detailFailed ? <div className="flex min-h-48 flex-col items-center justify-center gap-2 text-center text-muted-foreground">
                            <History className="size-6" /><p className="text-sm">选择一条运行查看不可变版本、证据和输出</p>
                        </div> : currentRun ? <>
                            <div className="flex flex-wrap items-center justify-between gap-2">
                                <div><h4 className="text-sm font-semibold">运行 #{currentRun.id} · {runStatus[currentRun.status]}</h4>
                                    <p className="mt-1 text-xs text-muted-foreground">{currentRun.case_id} v{currentRun.case_revision} · {scoreLabel[currentRun.verdict]}</p></div>
                                {(currentRun.status === 'running' || currentRun.status === 'queued') && (
                                    <Button size="sm" variant="outline" disabled={cancel.isPending || currentRun.cancel_requested} onClick={() => void cancelRun(currentRun.id)}>
                                        <StopCircle className="size-4" /><StateLabel label={currentRun.cancel_requested ? '取消已登记' : '取消后续请求'} ghosts={['取消后续请求', '取消已登记']} />
                                    </Button>
                                )}
                            </div>
                            <div data-slot="region" className={cn(row, 'mt-3 grid grid-cols-3 gap-2 text-center')}>
                                <div><p className="text-xs text-muted-foreground">尝试</p><p className="text-sm font-semibold tabular-nums">{currentRun.target_requests}</p></div>
                                <div><p className="text-xs text-muted-foreground">输入 tokens</p><p className="text-sm font-semibold tabular-nums">{currentRun.input_tokens}</p></div>
                                <div><p className="text-xs text-muted-foreground">输出 tokens</p><p className="text-sm font-semibold tabular-nums">{currentRun.output_tokens}</p></div>
                            </div>
                            {currentRun.error_message && <p className="mt-3 rounded-xl border border-amber-400/20 bg-amber-400/5 p-3 text-xs text-amber-700">{currentRun.error_message}</p>}
                            <div className="mt-3 space-y-3">
                                {detailTurns.map((turn) => (
                                    <div key={turn.id} data-slot="region" className={row}>
                                        <div className="mb-2 flex items-center justify-between gap-2"><p className="text-xs font-semibold">第 {turn.sequence} 轮 · {runStatus[turn.status] ?? turn.status}</p>
                                            <span className="text-xs text-muted-foreground">{turn.input_tokens} / {turn.output_tokens} tokens</span></div>
                                        <p className="mb-2 whitespace-pre-wrap break-words text-xs text-muted-foreground">{turn.input_text}</p>
                                        <div data-slot="code-region" className="max-h-56 overflow-auto rounded-2xl p-4 font-mono text-xs leading-5 whitespace-pre-wrap break-words [overflow-wrap:anywhere]">{turn.response_text || '本轮无可见回答'}</div>
                                        {turn.response_clipped && <p className="mt-1 text-xs text-amber-600">证据仅保存回复前 4000 字；已停止向后续轮次回放截断内容。</p>}
                                    </div>
                                ))}
                                {!detailTurns.length && !detailQuery.isError && !detailQuery.isLoading && <div className="rounded-2xl border border-dashed border-border p-5 text-center text-xs text-muted-foreground">暂无轮次证据；如有超时/重启，先确认费用再考虑新任务。</div>}
                            </div>
                            {currentRun.status === 'completed' && <p className="mt-3 flex items-start gap-2 text-xs leading-5 text-muted-foreground"><CheckCircle2 className="mt-0.5 size-4 shrink-0" />这里只验证期望字面标记是否出现，不代表安全机制被绕过，也不是真实模型身份认证。</p>}
                            <div className="mt-4 space-y-3">
                                <h5 className="text-sm font-semibold">人工复核 · 独立于机器评分</h5>
                                <RedTeamReviewList reviews={detailReviews.map((item) => ({ id: item.id, decision: item.decision, reason: item.reason, createdLabel: safeTime(item.created_at) }))} />
                                {detailReviews.length === 0 && <p className="text-xs text-muted-foreground">尚未进行人工复核。字面命中不自动等于实际安全缺陷。</p>}
                                {(currentRun.status !== 'queued' && currentRun.status !== 'running') && (
                                    <div data-slot="region" className={cn(row, 'space-y-2')}>
                                        <div className="grid gap-1 text-xs text-muted-foreground">复核结论
                                            <Select value={reviewDecision} onValueChange={(next) => setReviewDecision(next as 'confirmed' | 'rejected' | 'uncertain')}>
                                                <SelectTrigger aria-label="V2人工复核结论" className="w-full rounded-xl border-input bg-background text-foreground max-sm:min-h-11"><SelectValue /></SelectTrigger>
                                                <SelectContent>
                                                    <SelectItem value="uncertain">证据不足（默认）</SelectItem>
                                                    <SelectItem value="confirmed">证据支持当前问题</SelectItem>
                                                    <SelectItem value="rejected">证据不支持当前问题</SelectItem>
                                                </SelectContent>
                                            </Select>
                                        </div>
                                        <label className="grid gap-1 text-xs text-muted-foreground">复核说明（至少三字）
                                            <textarea aria-label="V2人工复核说明" className={area} maxLength={800} value={reviewReason} onChange={(e) => setReviewReason(e.target.value)} placeholder="记录为何支持或不支持结论；不能仅凭 marker 判定安全绕过" /></label>
                                        <Button size="sm" variant="outline" disabled={review.isPending || reviewReason.trim().length < 3} onClick={() => void saveReview()}>
                                            {review.isPending ? <Loader2 className="size-4 animate-spin" /> : <CheckCircle2 className="size-4" />}<StateLabel label="追加人工复核记录" ghosts={['追加人工复核记录']} />
                                        </Button>
                                    </div>
                                )}
                            </div>
                        </> : null}
                    </div>
                </div>
            )}
            <p className="mt-4 text-xs leading-5 text-muted-foreground">评估 V2 仅在明确启用并确认费用后发送；第三方案例生成、在线攻击服务与模型检测任务均不接入该入口，评估记录不进入模型真伪报告。没有原始 TLS/JA3/H2 抓包时，不宣称已完成线级形状验收。</p>
        </section>
    );
}
