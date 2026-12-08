'use client';

import { Fragment, useEffect, useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { ChevronDown, ChevronRight, Download, RefreshCw, SlidersHorizontal } from 'lucide-react';
import { Bar, BarChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts';
import { PageWrapper } from '@/components/common/PageWrapper';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { useAuthStore, useUserList } from '@/api/endpoints/user';
import { downloadUsageReport, useUsageReport, useUsageReportKeys, type UsageReport, type UsageReportQuery } from '@/api/endpoints/usage-report';
import { cacheRateBase, fromLog, type LogUsage } from '@/components/modules/dashboard/model';
import { formatMoneyAxis } from './dashboard/format';
import { CostBar, OTHERS_COLOR, Panel, Segmented, SLICE_COLORS } from '@/components/modules/dashboard/parts';
import { UsageMobileCards, type UsageMobileCellValues, type UsageMobileRow } from './usage-mobile-cards';

const card = 'min-w-0 rounded-3xl border border-border bg-card text-card-foreground shadow-sm';
const numberFormat = new Intl.NumberFormat('en', { maximumFractionDigits: 2 });
const compactFormat = new Intl.NumberFormat('en', { notation: 'compact', maximumFractionDigits: 2 });
// 后端字段缺失 / null / NaN / 数字字符串时不能写 0 或 "NaN"：格式化入口统一显式 “—”。
const finite = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v);
const number = (v: unknown) => (finite(v) ? (v >= 100000 ? compactFormat : numberFormat).format(v) : '—');
const money = (v: unknown, digits = 4) => (finite(v) ? `$${v.toFixed(digits)}` : '—');
// 两个计数都得是真数字才求和：null + null 不能变成 0 笔请求。
const requestCount = (success: unknown, failed: unknown) => (finite(success) && finite(failed) ? number(success + failed) : '—');
const textOf = (v: unknown) => (typeof v === 'string' && v.trim() ? v : '—');
export function usageCacheRate(u: LogUsage): string {
    const base = cacheRateBase(fromLog(u));
    return finite(u.cache_hit_token) && Number.isFinite(base) && base > 0 ? `${(u.cache_hit_token / base * 100).toFixed(1)}%` : '—';
}

/** Rank across the whole range so series and colors stay consistent from day to day. */
export function usageCostChart(daily: UsageReport['daily']) {
    const days = Array.isArray(daily) ? daily.filter((day) => day !== null && typeof day === 'object') : [];
    const totals = new Map<string, number>();
    for (const day of days) {
        // 成本不是真数字的条目直接不参榜：宁可少一个模型，也不给它记 0 美元。
        for (const [model, cost] of Object.entries(day.models ?? {})) {
            if (finite(cost)) totals.set(model, (totals.get(model) ?? 0) + cost);
        }
    }
    const ranked = [...totals.keys()].sort((a, b) => totals.get(b)! - totals.get(a)! || (a < b ? -1 : a > b ? 1 : 0));
    const top = ranked.slice(0, 5);
    const indices = new Map(top.map((model, i) => [model, `m${i}`]));
    const series: { key: string; model: string | null; color: string }[] = top.map((model, i) => ({ key: `m${i}`, model, color: SLICE_COLORS[i] }));
    if (ranked.length > top.length) series.push({ key: 'rest', model: null, color: OTHERS_COLOR });
    const chart = days.map(day => {
        const values: Record<string, number | null> = Object.fromEntries(series.map(s => [s.key, 0]));
        const invalid = new Set<string>();
        for (const [model, cost] of Object.entries(day.models ?? {})) {
            const key = indices.get(model) ?? 'rest';
            if (!(key in values)) continue;
            // 本日缺这个模型 = 真实 0；本日自己那条成本不合法 = null（未结算，不是 0 美元）。
            if (finite(cost)) values[key] = (values[key] ?? 0) + cost;
            else invalid.add(key);
        }
        invalid.forEach((key) => { values[key] = null; });
        return { date: typeof day.date === 'string' ? day.date.slice(5) : '—', ...values };
    });
    return { series, chart };
}

function Filter({ label, value, options, onChange, className = '' }: { label: string; value: string; options: [string, string][]; onChange: (value: string) => void; className?: string }) {
    return <Select value={value} onValueChange={onChange}>
        <SelectTrigger className={`${className} w-full min-w-0 rounded-xl`} aria-label={label}><SelectValue /></SelectTrigger>
        <SelectContent>{options.map(([id, name]) => <SelectItem key={id} value={id}>{name}</SelectItem>)}</SelectContent>
    </Select>;
}

/** 桌面表格的一行与手机卡片共用同一份格子值；share 的合法性判定只在这里写一次。 */
function usageCellValues(usage: LogUsage | null | undefined, total: unknown): UsageMobileCellValues {
    // 行数据可能缺 usage：整列显示 “—”，不要因为一行脏数据把表格抛崩。
    const u = usage ?? ({} as LogUsage);
    // 占比需要分母和分子都是真数字：任何一边不合法就是 “—”，不能写成 0.0%。
    const share = finite(total) && total > 0 && finite(u.total_cost) ? u.total_cost / total : null;
    return {
        requests: requestCount(u.request_success, u.request_failed),
        input: number(u.input_token),
        output: number(u.output_token),
        cacheHit: number(u.cache_hit_token),
        cacheWrite: number(u.cache_write_token),
        hitRate: usageCacheRate(u),
        cost: money(u.total_cost),
        share,
    };
}

function shareText(share: number | null): string {
    return share === null ? '—' : `${(share * 100).toFixed(1)}%`;
}

function UsageCells({ usage, total, compact }: { usage?: LogUsage | null; total: unknown; compact?: boolean }) {
    const values = usageCellValues(usage, total);
    const cell = `text-right tabular-nums${compact ? ' py-1' : ''}`;
    return <>
        {[values.requests, values.input, values.output, values.cacheHit, values.cacheWrite, values.hitRate, values.cost].map((value, i) => <TableCell key={i} className={cell}>{value}</TableCell>)}
        <TableCell className={`w-24 ${cell}`}>{shareText(values.share)}<CostBar ratio={values.share ?? 0} /></TableCell>
    </>;
}

export function Usage() {
    const user = useAuthStore(s => s.user);
    return user ? <UsagePage key={`${user.id}:${user.role}`} admin={user.role === 'admin'} /> : null;
}

function UsagePage({ admin }: { admin: boolean }) {
    const t = useTranslations('usageReport');
    const users = useUserList({ enabled: admin });
    const keys = useUsageReportKeys();
    const [query, setQuery] = useState<UsageReportQuery>({ range: '7d', group: 'model' });
    const [modelDraft, setModelDraft] = useState('');
    const [expanded, setExpanded] = useState<Record<string, boolean>>({});
    // 手机：次级筛选（用户 / Key / 模型 / 导出）默认收起，md+ 由 CSS 直接展开。
    const [moreOpen, setMoreOpen] = useState(false);
    const [exporting, setExporting] = useState(false);
    const [exportError, setExportError] = useState(false);
    const report = useUsageReport(query);
    const data = report.data;
    // summary / rows 都可能是半截响应：缺失时显式 “—”，不写 0 冒充账单。
    const summary = data?.summary;
    const rows = Array.isArray(data?.rows) ? data.rows.filter((row) => row !== null && typeof row === 'object') : [];
    const model = modelDraft.trim();
    const editing = model !== (query.model ?? '');
    useEffect(() => {
        if (!editing) return;
        const timer = setTimeout(() => {
            setQuery(q => ({ ...q, model: model || undefined }));
            setExpanded({});
        }, 300);
        return () => clearTimeout(timer);
    }, [editing, model]);
    const patch = (next: Partial<UsageReportQuery>) => {
        setQuery(q => ({ ...q, ...next }));
        setExpanded({});
        setExportError(false);
    };
    const availableKeys = (keys.data ?? []).filter(k => !query.user_id || k.user_id === query.user_id);
    const { series, chart } = useMemo(() => usageCostChart(data?.daily ?? []), [data?.daily]);
    const incomplete = query.range === 'custom' && !(query.start && query.end);
    const updating = editing || report.isPlaceholderData;
    const canExport = !!data && !incomplete && !updating && !report.isFetching && !report.isError && !exporting;
    const exportCSV = async () => {
        if (!canExport) return;
        setExporting(true); setExportError(false);
        try { await downloadUsageReport(query); } catch { setExportError(true); } finally { setExporting(false); }
    };
    const truncated = data && data.oldest_log_time > 0 && data.oldest_log_date && data.start < data.oldest_log_date;
    const headers = ['name', 'requests', 'input', 'output', 'cacheHit', 'cacheWrite', 'hitRate', 'cost', 'costShare'];
    // 桌面行与手机卡片共用同一份行视图：展开默认值、未知分组名、子模型过滤只算一次。
    const rowViews = rows.map((row, index) => {
        const models = Array.isArray(row.models) ? row.models.filter((item) => item !== null && typeof item === 'object') : [];
        const expandable = data?.group !== 'model' && models.length > 0;
        const open = expandable && (expanded[row.id] ?? (rows.length <= 2 && index === 0));
        // name 可能是 null / 数字 / 手改字符串：不是非空字符串就不拿它去 trim 或渲染。
        const name = typeof row.name !== 'string' || !row.name.trim() || ((data?.group === 'user' || data?.group === 'apikey') && row.id === '0') ? t('unknownGroup') : row.name;
        return {
            row, expandable, open, name,
            models: models.map((model) => ({ id: model.id, name: textOf(model.name), usage: model.usage })),
        };
    });
    const mobileRows: UsageMobileRow[] = rowViews.map(({ row, expandable, open, name, models }) => ({
        id: row.id,
        name,
        expandable,
        open,
        cells: usageCellValues(row.usage, summary?.total_cost),
        models: models.map((model) => ({ id: model.id, name: model.name, cells: usageCellValues(model.usage, summary?.total_cost) })),
    }));
    const mobileLabels = {
        requests: t('requests'), input: t('input'), output: t('output'), cacheHit: t('cacheHit'),
        cacheWrite: t('cacheWrite'), hitRate: t('hitRate'), cost: t('cost'), costShare: t('costShare'),
    };
    const toggleRow = (id: string, open: boolean) => setExpanded((curr) => ({ ...curr, [id]: !open }));
    return <PageWrapper className="h-full min-h-0 overflow-y-auto overscroll-contain space-y-3 pb-[calc(var(--mobile-nav-height)+1rem)] md:space-y-4 md:pb-4 rounded-t-3xl">
        <div className="flex min-w-0 items-center justify-between gap-2 px-1 text-xs text-muted-foreground sm:text-sm">
            <Button size="sm" variant="ghost" className="ml-auto shrink-0" disabled={incomplete || updating || report.isFetching} onClick={() => void report.refetch()}>
                <RefreshCw className={`size-4 ${report.isFetching ? 'motion-safe:animate-spin' : ''}`} />{t('refresh')}
            </Button>
        </div>
        {/* 手机：时间 / 维度各占满 4 格、单行横向滚动不折行；次级筛选默认收起，md+ 始终展开。 */}
        <div className={`${card} grid grid-cols-4 items-center gap-2 p-2 md:grid-cols-8 md:p-3 lg:grid-cols-12`}>
            <Segmented size="sm" className="col-span-4 max-w-full scroll-px-1 justify-self-start overflow-x-auto md:col-span-4 lg:col-span-3" ariaLabel={t('period')} value={query.range} onChange={range => patch({ range })} options={(['today', '7d', '30d', 'custom'] as const).map(value => ({ value, label: t(value) }))} />
            {query.range === 'custom' && <>
                <Input type="date" className="col-span-2 min-w-0 rounded-xl max-md:min-h-11 md:col-span-2 lg:col-span-2" aria-label={t('from')} value={query.start ?? ''} max={query.end || undefined} onChange={e => patch({ start: e.target.value })} />
                <Input type="date" className="col-span-2 min-w-0 rounded-xl max-md:min-h-11 md:col-span-2 lg:col-span-2" aria-label={t('to')} value={query.end ?? ''} min={query.start || undefined} onChange={e => patch({ end: e.target.value })} />
            </>}
            <Segmented size="sm" className="col-span-4 max-w-full scroll-px-1 justify-self-start overflow-x-auto md:col-span-4 lg:col-span-3" ariaLabel={t('groupBy')} value={query.group} onChange={group => patch({ group })} options={(['model', 'user', 'apikey', 'day'] as const).map(value => ({ value, label: t(value === 'apikey' ? 'key' : value) }))} />
            {/* 手机折叠头：图标 + 现有文案（不新增 locale），md+ 隐掉，桌面筛选项始终全部展开。 */}
            <button
                type="button"
                aria-expanded={moreOpen}
                aria-controls="usage-more-filters"
                onClick={() => setMoreOpen((v) => !v)}
                className="col-span-4 inline-flex min-h-11 items-center justify-center gap-1 rounded-xl border border-border bg-muted/40 px-2 text-xs text-muted-foreground md:hidden"
            >
                <SlidersHorizontal className="size-3.5" />{t('modelFilter')}
                <ChevronDown className={`size-3.5 transition-transform ${moreOpen ? 'rotate-180' : ''}`} />
            </button>
            <div id="usage-more-filters" className={`${moreOpen ? 'grid' : 'hidden'} col-span-4 min-w-0 grid-cols-4 items-center gap-2 md:col-span-8 md:grid md:grid-cols-8 lg:col-span-6 lg:grid-cols-12 [&>*]:min-w-0`}>
                {admin && <Filter className="col-span-2 lg:col-span-3" label={t('user')} value={String(query.user_id ?? 'all')} onChange={v => patch({ user_id: v === 'all' ? undefined : Number(v), api_key_id: undefined })} options={[[ 'all', t('allUsers')], ...(users.data ?? []).map(u => [String(u.id), u.username] as [string, string])]} />}
                <Filter label={t('key')} value={String(query.api_key_id ?? 'all')} onChange={v => patch({ api_key_id: v === 'all' ? undefined : Number(v) })} options={[[ 'all', t('allKeys')], ...availableKeys.map(k => [String(k.id), k.name] as [string, string])]} className={admin ? 'col-span-2 lg:col-span-3' : 'col-span-4 lg:col-span-6'} />
                <Input className="col-span-2 min-w-0 rounded-xl lg:col-span-3" aria-label={t('model')} placeholder={t('modelFilter')} value={modelDraft} onChange={e => { setModelDraft(e.target.value); setExportError(false); }} />
                <Button variant="outline" className="col-span-2 min-w-0 rounded-xl lg:col-span-3" disabled={!canExport} onClick={exportCSV}><Download className="size-4" />{t(exporting ? 'exporting' : 'export')}</Button>
            </div>
        </div>
        {(report.isError || exportError) && <div role="alert" className="flex items-center justify-between gap-2 rounded-2xl border border-destructive/40 p-3 text-sm text-destructive sm:p-4">
            {t(exportError ? 'exportError' : 'loadError')}<Button variant="outline" size="sm" className="shrink-0" disabled={exportError && !canExport} onClick={exportError ? exportCSV : () => void report.refetch()}>{t('retry')}</Button>
        </div>}
        {incomplete && <p className="px-1 text-xs text-muted-foreground sm:text-sm">{t('chooseDates')}</p>}
        {report.isLoading && !data && <div role="status" className="space-y-3"><span className="sr-only">{t('loading')}</span>
            <div aria-hidden="true" className="grid grid-cols-2 gap-2 md:grid-cols-3 md:gap-3 lg:grid-cols-6">{headers.slice(0, 6).map(k => <div key={k} className={`${card} h-24 motion-safe:animate-pulse bg-muted`} />)}</div>
        </div>}
        {updating && data && <p role="status" className="px-1 text-xs text-muted-foreground">{t('updating')}</p>}
        {data && !incomplete && <div aria-busy={updating} className={`space-y-4 transition-opacity ${updating ? 'opacity-60' : ''}`}>
            {truncated && <p className="rounded-xl border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs font-medium text-amber-800 sm:text-sm dark:text-amber-300">{t('retainedFrom', { date: data.oldest_log_date! })}</p>}
            {/* 例外：KPI 卡手机 2 列 / 平板 3 列 / 桌面 6 列；手机只留数字，副标题 sm+ 才出现。 */}
            <div className="grid min-w-0 grid-cols-2 gap-2 md:grid-cols-3 md:gap-3 lg:grid-cols-6">{[
                ['requests', requestCount(summary?.request_success, summary?.request_failed), t('successFailedCount', { success: number(summary?.request_success), failed: number(summary?.request_failed) })],
                ['input', number(summary?.input_token), t('tokens')], ['output', number(summary?.output_token), t('tokens')],
                ['cacheHit', number(summary?.cache_hit_token), t('tokens')], ['hitRate', summary ? usageCacheRate(summary) : '—', t('cacheNote')], ['cost', money(summary?.total_cost, 2), 'USD'],
            ].map(([label, value, sub]) => <div key={label} className={`${card} p-2 sm:p-4`}><p className="text-xs text-muted-foreground">{t(label)}</p><p className="my-1 text-lg font-semibold tabular-nums sm:my-2 sm:text-2xl">{value}</p><p className="hidden text-xs text-muted-foreground sm:block">{sub}</p></div>)}</div>
            <Panel title={t('dailyCost')} right={<span className="min-w-0 truncate text-right text-xs text-muted-foreground" title={`${data.start} — ${data.end} · USD`}>{data.start} — {data.end} · USD</span>}>
                <div className="h-44"><ResponsiveContainer width="100%" height="100%"><BarChart data={chart} maxBarSize={22}>
                    <CartesianGrid vertical={false} stroke="var(--border)" /><XAxis dataKey="date" axisLine={false} tickLine={false} tick={{ fontSize: 11 }} />
                    <YAxis axisLine={false} tickLine={false} tick={{ fontSize: 11 }} tickFormatter={v => formatMoneyAxis(v)} /><Tooltip formatter={v => money(v)} />
                    {series.map(s => <Bar key={s.key} dataKey={s.key} name={s.model ?? t('others')} stackId="cost" fill={s.color} isAnimationActive={false} />)}
                </BarChart></ResponsiveContainer></div>
                <div className="mt-2 flex flex-wrap justify-center gap-x-5 gap-y-1 text-xs text-muted-foreground">{series.map(s => <span key={s.key}><span style={{ color: s.color }}>●</span> {s.model ?? t('others')}</span>)}</div>
            </Panel>
            <section className={`${card} overflow-hidden`}>
                {/* <md：一行一张卡，八个指标 + 占比条，展开子模型与桌面同一套状态。 */}
                <UsageMobileCards rows={mobileRows} labels={mobileLabels} emptyText={t('emptyUsage')} onToggle={toggleRow} disabled={updating} />
                {/* md+：保留完整九列桌面表（名称 + 8 个指标）；手机上不再渲染这张表。 */}
                <div className="hidden md:block" data-usage-table="true">
                    <Table className="min-w-full"><TableHeader><TableRow>{headers.map(h => <TableHead key={h} className={h === 'name' ? 'text-left' : 'text-right'}>{t(h)}</TableHead>)}</TableRow></TableHeader><TableBody>{rowViews.map(({ row, expandable, open, name, models }) => (
                        <Fragment key={row.id}><TableRow><TableCell>{expandable ? <button type="button" data-compact="true" disabled={updating} aria-expanded={open} className="flex items-center gap-2 font-medium" onClick={() => toggleRow(row.id, open)}>{open ? <ChevronDown className="size-3" /> : <ChevronRight className="size-3" />}{name}</button> : <span className="font-medium">{name}</span>}</TableCell>
                            <UsageCells usage={row.usage} total={summary?.total_cost} /></TableRow>
                            {open && models.map(m => <TableRow key={m.id} className="bg-muted/30 text-xs text-muted-foreground"><TableCell className="py-1 pl-8">↳ {m.name}</TableCell><UsageCells usage={m.usage} total={summary?.total_cost} compact /></TableRow>)}
                        </Fragment>
                    ))}</TableBody></Table>
                    {rows.length === 0 && <p className="p-10 text-center text-sm text-muted-foreground">{t('emptyUsage')}</p>}
                </div>
            </section>
        </div>}
        <p className="text-xs text-muted-foreground">{t('snapshot')}</p>
    </PageWrapper>;
}
