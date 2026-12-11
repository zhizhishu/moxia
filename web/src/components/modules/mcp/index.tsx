'use client';

import { useEffect, useMemo, useState, useSyncExternalStore } from 'react';
import type { CSSProperties } from 'react';
import { useTranslations } from 'next-intl';
import { Check, Copy, ChevronDown, ImagePlus, Plug, Settings2, ChartColumn } from 'lucide-react';
import { PageWrapper } from '@/components/common/PageWrapper';
import { toast } from '@/components/common/Toast';
import { Button } from '@/components/ui/button';
import { Switch } from '@/components/ui/switch';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { getApiErrorMessage } from '@/api/error-message';
import { API_BASE_URL } from '@/api/client';
import { useAuthStore } from '@/api/endpoints/user';
import { useAPIKeyList } from '@/api/endpoints/apikey';
import { useModelList } from '@/api/endpoints/model';
import { useSettingList, useSetSetting, SettingKey } from '@/api/endpoints/setting';
import { useMCPStats, MCP_RANGES, type MCPRange, type MCPStats, type MCPUsage } from '@/api/endpoints/mcp';
import { mcpServerUrl } from './endpoint-url';
import { sharePercent } from './breakdown-share';

const card = 'min-w-0 rounded-3xl border border-border bg-card p-6 space-y-5';
const subscribeOrigin = () => () => {};
const getOrigin = () => window.location.origin;
const getServerOrigin = () => '';
const PLACEHOLDER_KEY = 'sk-moxia-xxxxxxxx';

const money = (value: number) => `$${value.toFixed(value >= 100 ? 2 : 4)}`;
const maskKey = (key: string) => (key.length > 12 ? `${key.slice(0, 7)}…${key.slice(-4)}` : key);

/** 管理员总开关：关掉后所有客户端立即无法调用。保存失败必须说清楚原因。 */
function AdminSwitch() {
    const t = useTranslations('mcp');
    const settings = useSettingList();
    const update = useSetSetting();
    const enabled = settings.data?.find((item) => item.key === SettingKey.MCPEnabled)?.value === 'true';
    const toggle = (on: boolean) => update.mutate(
        { key: SettingKey.MCPEnabled, value: String(on) },
        { onError: (error) => toast.error(t('settingsError'), { description: getApiErrorMessage(error) }) },
    );
    return <div className="flex items-center justify-between gap-4 rounded-2xl bg-surface-region px-4 py-3" data-slot="region">
        <div><div className="text-sm font-semibold">{t('globalEnabled')}</div><div className="text-xs text-muted-foreground">{t(enabled ? 'globalOnHint' : 'globalOffHint')}</div></div>
        <Switch aria-label={t('globalEnabled')} checked={enabled} disabled={!settings.data || update.isPending} onCheckedChange={toggle} />
    </div>;
}

/** 高级设置：默认模型与单个工具开关，平时折叠。 */
function AdminAdvanced() {
    const t = useTranslations('mcp');
    const [open, setOpen] = useState(false);
    const settings = useSettingList();
    const models = useModelList();
    const update = useSetSetting();
    const value = (key: string) => settings.data?.find((item) => item.key === key)?.value;
    const defaultModel = value(SettingKey.MCPDefaultModel) ?? '';
    const options = [...new Set([defaultModel, ...(models.data ?? []).map((model) => model.name)].filter(Boolean))];
    const disabled = !settings.data || update.isPending;

    return <section className="rounded-3xl border border-border bg-card px-6 py-4">
        <button type="button" className="flex w-full items-center justify-between gap-3 text-left" aria-expanded={open} onClick={() => setOpen(!open)}>
            <span className="flex items-center gap-3"><Settings2 className="size-4 text-muted-foreground" /><span className="text-sm font-semibold">{t('advanced')}</span></span>
            <ChevronDown className={`size-4 text-muted-foreground transition-transform ${open ? 'rotate-180' : ''}`} />
        </button>
        {open && <div className="mt-4 space-y-4">
            {(settings.isError || models.isError || update.isError) && <p role="alert" className="text-sm text-destructive">{t('settingsError')}</p>}
            <div className="flex flex-wrap items-center gap-3"><label htmlFor="mcp-model" className="text-sm">{t('fallbackModel')}</label><Select value={defaultModel} disabled={disabled || models.isLoading} onValueChange={(next) => update.mutate({ key: SettingKey.MCPDefaultModel, value: next })}><SelectTrigger id="mcp-model" className="w-72 rounded-xl text-xs"><SelectValue placeholder={t('fallbackModel')} /></SelectTrigger><SelectContent>{options.map((name) => <SelectItem key={name} value={name}>{name}</SelectItem>)}</SelectContent></Select><span className="text-xs text-muted-foreground">{t('fallbackModelHint')}</span></div>
            <Table><TableHeader><TableRow><TableHead>{t('tool')}</TableHead><TableHead>{t('description')}</TableHead><TableHead className="text-right">{t('enabled')}</TableHead></TableRow></TableHeader>
                <TableBody>{[
                    { name: 'generate_image', key: SettingKey.MCPGenerateEnabled, description: 'generateDescription' },
                    { name: 'edit_image', key: SettingKey.MCPEditEnabled, description: 'editDescription' },
                ].map((tool) => <TableRow key={tool.name}><TableCell className="py-3"><div className="flex items-center gap-2"><ImagePlus className="size-4 text-muted-foreground" /><code className="text-xs font-medium">{tool.name}</code></div></TableCell><TableCell className="text-sm text-muted-foreground">{t(tool.description)}</TableCell><TableCell className="text-right"><Switch aria-label={`${tool.name} ${t('enabled')}`} checked={value(tool.key) === 'true'} disabled={disabled} onCheckedChange={(on) => update.mutate({ key: tool.key, value: String(on) })} /></TableCell></TableRow>)}</TableBody>
            </Table>
        </div>}
    </section>;
}

/** 选当前账号自己的 Key；只在网页账号登录时挂载（API Key 登录不调用列表接口）。 */
function KeyPicker({ userId, value, onChange }: { userId?: number; value: string; onChange: (key: string) => void }) {
    const t = useTranslations('mcp');
    const keys = useAPIKeyList();
    const own = useMemo(() => (keys.data ?? []).filter((key) => key.enabled && (key.user_id === undefined || key.user_id === userId)), [keys.data, userId]);
    const current = own.find((key) => key.api_key === value) ?? own[0];
    useEffect(() => { if (current && current.api_key !== value) onChange(current.api_key); }, [current, value, onChange]);
    if (keys.isLoading) return <span className="text-xs text-muted-foreground">{t('loading')}</span>;
    if (own.length === 0) return <span className="text-xs text-muted-foreground">{t('noKey')}</span>;
    return <div className="flex w-full min-w-0 flex-col gap-2 sm:w-auto sm:flex-row sm:items-center"><span className="shrink-0 text-xs text-muted-foreground">{t('useKey')}</span>
        <Select value={current?.api_key ?? ''} onValueChange={onChange}><SelectTrigger aria-label={t('useKey')} className="w-full min-w-0 max-w-64 rounded-xl text-xs sm:w-64"><SelectValue /></SelectTrigger>
            <SelectContent>{own.map((key) => <SelectItem key={key.id} value={key.api_key}>{key.name || `#${key.id}`} · {maskKey(key.api_key)}</SelectItem>)}</SelectContent></Select></div>;
}

const BREAKDOWN_TABS = ['byChannel', 'byUser'] as const;
type BreakdownTab = (typeof BREAKDOWN_TABS)[number];
type BreakdownRow = MCPUsage & { id: number; name: string };

/**
 * 渠道 / 用户消耗明细。
 *
 * 两份表不再并排挤成两列六栏：窄屏一列放不下六栏，并排只会把数字压成省略号。
 * 现在用页签一次看一份——手机每行一张卡（名称在上，次数/费用在中，图片/失败/占比在下），
 * 桌面仍是完整六列表；同一份数据、同一套判定，只是排版随视口切换。
 */
function Breakdown({ channels, users, totalCost }: { channels?: MCPStats['top_channels']; users?: MCPStats['top_users']; totalCost: number }) {
    const t = useTranslations('mcp');
    const [tab, setTab] = useState<BreakdownTab>('byChannel');
    const label = t(tab === 'byChannel' ? 'channel' : 'user');
    const rows: BreakdownRow[] = tab === 'byChannel'
        ? (channels ?? []).map((row) => ({ ...row, id: row.channel_id }))
        : (users ?? []).map((row) => ({ ...row, id: row.user_id }));
    const share = (cost: number) => sharePercent(cost, totalCost);
    return <section className={card}>
        <div role="tablist" aria-label={t('usage')} data-slot="seg-glide" style={{ '--seg-n': BREAKDOWN_TABS.length, '--seg-i': Math.max(0, BREAKDOWN_TABS.indexOf(tab)), '--seg-radius': '0.5rem' } as CSSProperties} className="grid w-full grid-cols-2 rounded-xl bg-muted p-1">
            <span aria-hidden="true" data-seg-pill="" />
            {BREAKDOWN_TABS.map((id) => <button
                key={id}
                type="button"
                role="tab"
                aria-selected={tab === id}
                onClick={() => setTab(id)}
                className={`min-h-11 rounded-lg px-3 text-sm font-medium transition-colors md:min-h-8 ${tab === id ? 'text-foreground' : 'text-muted-foreground'}`}
            >{id === 'byChannel' ? t('tabs.byChannel') : t('tabs.byUser')}</button>)}
        </div>
        <div role="tabpanel" aria-label={tab === 'byChannel' ? t('tabs.byChannel') : t('tabs.byUser')} className="min-w-0">
            <ul className="space-y-2 md:hidden">
                {rows.length === 0
                    ? <li className="rounded-2xl border border-dashed border-border/70 bg-muted/20 p-6 text-center text-sm text-muted-foreground">{t('empty')}</li>
                    : rows.map((row) => <li key={row.id} className="rounded-2xl bg-surface-region p-4" data-slot="region">
                        <p className="truncate text-sm font-medium">{row.name || `#${row.id}`}</p>
                        <p className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-2 text-sm tabular-nums">
                            <span>{t('calls')} {row.calls}</span>
                            <span>{t('cost')} {money(row.cost)}</span>
                        </p>
                        <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-2 text-xs text-muted-foreground tabular-nums">
                            <span>{t('images')} {row.images}</span>
                            <span className={row.failed > 0 ? 'text-destructive' : undefined}>{t('failed')} {row.failed}</span>
                            <div className="ml-auto flex items-center gap-2">
                                <span className="shrink-0">{t('share')}</span>
                                <span className="h-1.5 w-20 shrink-0 overflow-hidden rounded-full bg-muted"><span className="block h-full rounded-full bg-primary" style={{ width: `${share(row.cost)}%` }} /></span>
                            </div>
                        </div>
                    </li>)}
            </ul>
            <div className="hidden md:block">
                <Table><TableHeader><TableRow><TableHead>{label}</TableHead><TableHead className="text-right">{t('calls')}</TableHead><TableHead className="text-right">{t('images')}</TableHead><TableHead className="text-right">{t('cost')}</TableHead><TableHead className="text-right">{t('failed')}</TableHead><TableHead className="w-28">{t('share')}</TableHead></TableRow></TableHeader>
                    <TableBody>{rows.length === 0 ? <TableRow><TableCell colSpan={6} className="py-6 text-center text-muted-foreground">{t('empty')}</TableCell></TableRow> : rows.map((row) => <TableRow key={row.id}>
                        <TableCell className="py-3">{row.name || `#${row.id}`}</TableCell>
                        <TableCell className="text-right tabular-nums">{row.calls}</TableCell>
                        <TableCell className="text-right tabular-nums">{row.images}</TableCell>
                        <TableCell className="text-right tabular-nums">{money(row.cost)}</TableCell>
                        <TableCell className={`text-right tabular-nums ${row.failed > 0 ? 'text-destructive' : ''}`}>{row.failed}</TableCell>
                        <TableCell><div className="h-1.5 w-24 overflow-hidden rounded-full bg-muted"><div className="h-full rounded-full bg-primary" style={{ width: `${share(row.cost)}%` }} /></div></TableCell>
                    </TableRow>)}</TableBody>
                </Table>
            </div>
        </div>
    </section>;
}

export function MCP() {
    const t = useTranslations('mcp');
    const user = useAuthStore((state) => state.user);
    const isAPIKeyAuth = useAuthStore((state) => state.isAPIKeyAuth);
    const token = useAuthStore((state) => state.token);
    const isAdmin = user?.role === 'admin';
    const [days, setDays] = useState<MCPRange>(7);
    const stats = useMCPStats(user?.id, days);
    const origin = useSyncExternalStore(subscribeOrigin, getOrigin, getServerOrigin);
    const [picked, setPicked] = useState('');
    const [copied, setCopied] = useState<'' | 'url' | 'config' | 'error'>('');
    const apiKey = (isAPIKeyAuth ? token : picked) || PLACEHOLDER_KEY;
    // API_BASE_URL 默认 '.'（同源）→ 用当前页面 origin；带路径或绝对地址（分域部署）时按它来，
    // 复制出去的是后端真地址，不会把面板自己的域名拼错。
    const url = mcpServerUrl(origin, API_BASE_URL);
    const config = (key: string) => JSON.stringify({ mcpServers: { moxia: { url, headers: { Authorization: `Bearer ${key}` } } } }, null, 2);
    const statsUnavailable = !user?.id;

    async function copy(kind: 'url' | 'config') {
        try { await navigator.clipboard.writeText(kind === 'url' ? url : config(apiKey)); setCopied(kind); }
        catch { setCopied('error'); }
    }
    const rangeLabel: Record<MCPRange, string> = { 1: t('range1'), 7: t('range7'), 30: t('range30') };
    const copyLabel = (kind: 'url' | 'config') => copied === kind ? t('copied') : copied === 'error' ? t('copyFailed') : t(kind === 'url' ? 'copyUrl' : 'copyConfig');

    return <div className="h-full overflow-x-hidden overflow-y-auto overscroll-contain pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4"><PageWrapper className="space-y-5">
        <section className={card}>
            <div className="flex flex-wrap items-center justify-between gap-4">
                <div className="flex items-center gap-3"><div className="rounded-xl bg-muted p-2"><Plug className="size-5" /></div><div><h2 className="text-lg font-bold">{t('endpoint')}</h2></div></div>
                {!isAPIKeyAuth && user && <KeyPicker userId={user.id} value={picked} onChange={setPicked} />}
            </div>
            {isAdmin && <AdminSwitch />}
            <div className="flex flex-wrap items-center gap-2 rounded-2xl p-4 font-mono text-xs" data-slot="code-region">
                <code title={url ? `${url}/sse` : undefined} className="w-full min-w-0 break-all text-sm font-medium sm:w-auto sm:flex-1">{url}</code>
                <div className="flex w-full min-w-0 gap-2 sm:w-auto sm:shrink-0">
                    <Button size="sm" variant="secondary" className="min-w-0 flex-1 sm:flex-none" disabled={!url} onClick={() => copy('url')}>{copied === 'url' ? <Check className="size-3.5" /> : <Copy className="size-3.5" />}<span data-slot="state-stack"><span key={copyLabel('url')} data-state-label="">{copyLabel('url')}</span><span aria-hidden="true" data-ghost={t('copyUrl')} /><span aria-hidden="true" data-ghost={t('copied')} /><span aria-hidden="true" data-ghost={t('copyFailed')} /></span></Button>
                    <Button size="sm" className="min-w-0 flex-1 sm:flex-none" disabled={!url} onClick={() => copy('config')}>{copied === 'config' ? <Check className="size-3.5" /> : <Copy className="size-3.5" />}<span data-slot="state-stack"><span key={copyLabel('config')} data-state-label="">{copyLabel('config')}</span><span aria-hidden="true" data-ghost={t('copyConfig')} /><span aria-hidden="true" data-ghost={t('copied')} /><span aria-hidden="true" data-ghost={t('copyFailed')} /></span></Button>
                </div>
            </div>
            <pre className="min-w-0 max-w-full overflow-x-auto overscroll-x-contain rounded-2xl p-4 font-mono text-xs leading-relaxed" data-slot="code-region"><code className="block w-max min-w-full pr-2">{config(apiKey === PLACEHOLDER_KEY ? PLACEHOLDER_KEY : maskKey(apiKey))}</code></pre>
        </section>
        <section className={card}>
            <div className="flex flex-wrap items-center justify-between gap-3">
                <div className="flex items-center gap-3"><div className="rounded-xl bg-muted p-2"><ChartColumn className="size-5" /></div><div><h2 className="text-lg font-bold">{t(isAdmin ? 'usage' : 'ownUsage')}</h2></div></div>
                {!statsUnavailable && <div className="inline-grid shrink-0 grid-flow-col auto-cols-fr rounded-xl bg-muted p-1" role="tablist" data-slot="seg-glide" style={{ '--seg-n': MCP_RANGES.length, '--seg-i': Math.max(0, MCP_RANGES.indexOf(days)), '--seg-radius': '0.5rem' } as CSSProperties}><span aria-hidden="true" data-seg-pill="" />{MCP_RANGES.map((range) => <button key={range} type="button" role="tab" aria-selected={days === range} onClick={() => setDays(range)} className={`min-h-11 whitespace-nowrap rounded-lg px-3 text-xs font-medium md:min-h-8 ${days === range ? 'text-foreground' : 'text-muted-foreground'}`}>{rangeLabel[range]}</button>)}</div>}
            </div>
            {statsUnavailable ? <p className="text-sm text-muted-foreground">{t('statsUnavailableApiKey')}</p> : stats.isLoading ? <p className="text-sm text-muted-foreground">{t('loading')}</p> : stats.isError ? <p role="alert" className="text-sm text-destructive">{t('usageError')}</p> : stats.data &&
                <div className="grid grid-cols-2 gap-3 md:grid-cols-4">{(['calls', 'images', 'cost', 'failed'] as const).map((label) => <div key={label} className="rounded-2xl bg-surface-region p-4" data-slot="region"><div className="text-xs text-muted-foreground">{t(label)}</div><div className="mt-2 text-2xl font-semibold tracking-tight tabular-nums">{label === 'cost' ? money(stats.data.totals.cost) : stats.data.totals[label]}</div></div>)}</div>}
        </section>
        {isAdmin && stats.data && <Breakdown channels={stats.data.top_channels} users={stats.data.top_users} totalCost={stats.data.totals.cost} />}
        {isAdmin && <AdminAdvanced />}
    </PageWrapper></div>;
}
