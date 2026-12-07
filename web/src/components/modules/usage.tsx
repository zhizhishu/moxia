'use client';

import { Fragment, useEffect, useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { ArrowLeftRight, ChevronDown, ChevronRight, Download, RefreshCw } from 'lucide-react';
import { Bar, BarChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts';
import { PageWrapper } from '@/components/common/PageWrapper';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { useAuthStore, useUserList } from '@/api/endpoints/user';
import { downloadUsageReport, useUsageReport, useUsageReportKeys, type UsageReport, type UsageReportQuery } from '@/api/endpoints/usage-report';
import { cacheRateBase, fromLog, type LogUsage } from '@/components/modules/dashboard/model';
import { CostBar, OTHERS_COLOR, Panel, Segmented, SLICE_COLORS } from '@/components/modules/dashboard/parts';

const card = 'min-w-0 rounded-3xl border border-card-border bg-card text-card-foreground custom-shadow';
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
        <SelectTrigger className={`${className} w-full rounded-xl sm:w-fit sm:max-w-52`} aria-label={label}><SelectValue /></SelectTrigger>
        <SelectContent>{options.map(([id, name]) => <SelectItem key={id} value={id}>{name}</SelectItem>)}</SelectContent>
    </Select>;
}

function UsageCells({ usage, total }: { usage?: LogUsage | null; total: unknown }) {
    // 行数据可能缺 usage：整列显示 “—”，不要因为一行脏数据把表格抛崩。
    const u = usage ?? ({} as LogUsage);
    // 占比需要分母和分子都是真数字：任何一边不合法就是 “—”，不能写成 0.0%。
    const share = finite(total) && total > 0 && finite(u.total_cost) ? u.total_cost / total : null;
    return <>
        {[requestCount(u.request_success, u.request_failed), number(u.input_token), number(u.output_token), number(u.cache_hit_token), number(u.cache_write_token), usageCacheRate(u), money(u.total_cost)].map((value, i) => <TableCell key={i} className="text-right tabular-nums">{value}</TableCell>)}
        <TableCell className="w-24 text-right tabular-nums">{share === null ? '—' : `${(share * 100).toFixed(1)}%`}<CostBar ratio={share ?? 0} /></TableCell>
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
    return <PageWrapper className="h-full min-h-0 overflow-y-auto overscroll-contain space-y-3 pb-24 md:space-y-4 md:pb-4 rounded-t-3xl">
        <div className="flex items-center justify-between gap-2 px-1 text-sm text-muted-foreground">
            <p>{t('subtitle')}</p>
            <Button size="sm" variant="ghost" disabled={incomplete || updating || report.isFetching} onClick={() => void report.refetch()}>
                <RefreshCw className={`size-4 ${report.isFetching ? 'motion-safe:animate-spin' : ''}`} />{t('refresh')}
            </Button>
        </div>
        <div className={`${card} grid grid-cols-2 items-center gap-2 p-3 sm:flex sm:flex-wrap`}>
            <Segmented size="sm" className="col-span-2 justify-self-start max-sm:flex-wrap" ariaLabel={t('period')} value={query.range} onChange={range => patch({ range })} options={(['today', '7d', '30d', 'custom'] as const).map(value => ({ value, label: t(value) }))} />
            {query.range === 'custom' && <>
                <Input type="date" className="rounded-xl sm:w-40" aria-label={t('from')} value={query.start ?? ''} max={query.end || undefined} onChange={e => patch({ start: e.target.value })} />
                <Input type="date" className="rounded-xl sm:w-40" aria-label={t('to')} value={query.end ?? ''} min={query.start || undefined} onChange={e => patch({ end: e.target.value })} />
            </>}
            <Segmented size="sm" className="col-span-2 justify-self-start max-sm:flex-wrap" ariaLabel={t('groupBy')} value={query.group} onChange={group => patch({ group })} options={(['model', 'user', 'apikey', 'day'] as const).map(value => ({ value, label: t(value === 'apikey' ? 'key' : value) }))} />
            {admin && <Filter label={t('user')} value={String(query.user_id ?? 'all')} onChange={v => patch({ user_id: v === 'all' ? undefined : Number(v), api_key_id: undefined })} options={[[ 'all', t('allUsers')], ...(users.data ?? []).map(u => [String(u.id), u.username] as [string, string])]} />}
            <Filter label={t('key')} value={String(query.api_key_id ?? 'all')} onChange={v => patch({ api_key_id: v === 'all' ? undefined : Number(v) })} options={[[ 'all', t('allKeys')], ...availableKeys.map(k => [String(k.id), k.name] as [string, string])]} className={!admin ? 'col-span-2' : ''} />
            <Input className="rounded-xl sm:w-44" aria-label={t('model')} placeholder={t('modelFilter')} value={modelDraft} onChange={e => { setModelDraft(e.target.value); setExportError(false); }} />
            <Button variant="outline" className="ml-auto rounded-xl" disabled={!canExport} onClick={exportCSV}><Download className="size-4" />{t(exporting ? 'exporting' : 'export')}</Button>
        </div>
        {(report.isError || exportError) && <div role="alert" className="flex items-center justify-between rounded-2xl border border-destructive/40 p-4 text-sm text-destructive">
            {t(exportError ? 'exportError' : 'loadError')}<Button variant="outline" size="sm" disabled={exportError && !canExport} onClick={exportError ? exportCSV : () => void report.refetch()}>{t('retry')}</Button>
        </div>}
        {incomplete && <p className="text-sm text-muted-foreground">{t('chooseDates')}</p>}
        {report.isLoading && !data && <div role="status" className="space-y-3"><span className="sr-only">{t('loading')}</span>
            <div aria-hidden="true" className="grid grid-cols-2 gap-3 lg:grid-cols-6">{headers.slice(0, 6).map(k => <div key={k} className={`${card} h-24 motion-safe:animate-pulse bg-muted`} />)}</div>
        </div>}
        {updating && data && <p role="status" className="text-xs text-muted-foreground">{t('updating')}</p>}
        {data && !incomplete && <div aria-busy={updating} className={`space-y-4 transition-opacity ${updating ? 'opacity-60' : ''}`}>
            {truncated && <p className="rounded-xl border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-sm font-medium text-amber-800 dark:text-amber-300">{t('retainedFrom', { date: data.oldest_log_date! })}</p>}
            <div className="grid grid-cols-2 gap-3 lg:grid-cols-6">{[
                ['requests', requestCount(summary?.request_success, summary?.request_failed), t('successFailedCount', { success: number(summary?.request_success), failed: number(summary?.request_failed) })],
                ['input', number(summary?.input_token), t('tokens')], ['output', number(summary?.output_token), t('tokens')],
                ['cacheHit', number(summary?.cache_hit_token), t('tokens')], ['hitRate', summary ? usageCacheRate(summary) : '—', t('cacheNote')], ['cost', money(summary?.total_cost, 2), 'USD'],
            ].map(([label, value, sub]) => <div key={label} className={`${card} p-4`}><p className="text-xs text-muted-foreground">{t(label)}</p><p className="my-2 text-2xl font-semibold tabular-nums">{value}</p><p className="text-xs text-muted-foreground">{sub}</p></div>)}</div>
            <Panel title={t('dailyCost')} right={<span className="text-xs text-muted-foreground">{data.start} — {data.end} · USD</span>}>
                <div className="h-44"><ResponsiveContainer width="100%" height="100%"><BarChart data={chart} maxBarSize={22}>
                    <CartesianGrid vertical={false} stroke="var(--border)" /><XAxis dataKey="date" axisLine={false} tickLine={false} tick={{ fontSize: 11 }} />
                    <YAxis axisLine={false} tickLine={false} tick={{ fontSize: 11 }} tickFormatter={v => money(v)} /><Tooltip formatter={v => money(v)} />
                    {series.map(s => <Bar key={s.key} dataKey={s.key} name={s.model ?? t('others')} stackId="cost" fill={s.color} isAnimationActive={false} />)}
                </BarChart></ResponsiveContainer></div>
                <div className="mt-2 flex flex-wrap justify-center gap-x-5 gap-y-1 text-xs text-muted-foreground">{series.map(s => <span key={s.key}><span style={{ color: s.color }}>●</span> {s.model ?? t('others')}</span>)}</div>
            </Panel>
            <section className={`${card} overflow-hidden`}>
                <div className="relative">
                    {/* 手机上 9 列可横向滑动：表头上方给左右箭头提示（桌面 sm+ 原样）。 */}
                    <div aria-hidden="true" className="flex justify-end border-b border-border/50 px-3 py-1 text-muted-foreground/70 sm:hidden"><ArrowLeftRight className="size-4" /></div>
                    <Table className="min-w-[44rem] sm:min-w-full"><TableHeader><TableRow>{headers.map(h => <TableHead key={h} className={h === 'name' ? 'text-left' : 'text-right'}>{t(h)}</TableHead>)}</TableRow></TableHeader><TableBody>{rows.map((row, index) => {
                        const models = Array.isArray(row.models) ? row.models.filter((item) => item !== null && typeof item === 'object') : [];
                        const expandable = data.group !== 'model' && models.length > 0;
                        const open = expandable && (expanded[row.id] ?? (rows.length <= 2 && index === 0));
                        // name 可能是 null / 数字 / 手改字符串：不是非空字符串就不拿它去 trim 或渲染。
                        const name = typeof row.name !== 'string' || !row.name.trim() || ((data.group === 'user' || data.group === 'apikey') && row.id === '0') ? t('unknownGroup') : row.name;
                        return <Fragment key={row.id}><TableRow><TableCell>{expandable ? <button type="button" disabled={updating} aria-expanded={open} className="flex items-center gap-2 font-medium" onClick={() => setExpanded(curr => ({ ...curr, [row.id]: !open }))}>{open ? <ChevronDown className="size-3" /> : <ChevronRight className="size-3" />}{name}</button> : <span className="font-medium">{name}</span>}</TableCell>
                            <UsageCells usage={row.usage} total={summary?.total_cost} /></TableRow>
                            {open && models.map(m => <TableRow key={m.id} className="bg-muted/30 text-xs text-muted-foreground"><TableCell className="pl-8">↳ {textOf(m.name)}</TableCell><UsageCells usage={m.usage} total={summary?.total_cost} /></TableRow>)}
                        </Fragment>;
                    })}</TableBody></Table>
                </div>
                {rows.length === 0 && <p className="p-10 text-center text-sm text-muted-foreground">{t('emptyUsage')}</p>}
            </section>
        </div>}
        <p className="text-xs text-muted-foreground">{t('snapshot')}</p>
    </PageWrapper>;
}
