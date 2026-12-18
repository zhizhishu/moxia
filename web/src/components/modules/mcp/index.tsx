'use client';

import { useEffect, useMemo, useState, useSyncExternalStore } from 'react';
import type { CSSProperties } from 'react';
import { useTranslations } from 'next-intl';
import { Check, Copy, ChevronDown, Plug, ChartColumn } from 'lucide-react';
import { PageWrapper } from '@/components/common/PageWrapper';
import { toast } from '@/components/common/Toast';
import { Button } from '@/components/ui/button';
import { Switch } from '@/components/ui/switch';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { getApiErrorMessage } from '@/api/error-message';
import { API_BASE_URL } from '@/api/client';
import { useAuthStore } from '@/api/endpoints/user';
import { useAPIKeyList } from '@/api/endpoints/apikey';
import { useModelList } from '@/api/endpoints/model';
import { useSettingList, useSetSetting, SettingKey } from '@/api/endpoints/setting';
import { useMCPStats, MCP_RANGES, type MCPRange } from '@/api/endpoints/mcp';
import { useNavStore } from '../navbar/nav-store';
import { useLogPresetStore } from '../log/log-preset';
import { localDateInput } from '../log/log-page-model';
import { mcpServerUrl } from './endpoint-url';
import { card, useActivityTime } from './mcp-format';
import { Overview } from './mcp-overview';
import { Breakdown } from './mcp-breakdown';
import { Failures, Recent } from './mcp-recent';

const subscribeOrigin = () => () => {};
const getOrigin = () => window.location.origin;
const getServerOrigin = () => '';
const PLACEHOLDER_KEY = 'sk-moxia-xxxxxxxx';

const maskKey = (key: string) => (key.length > 12 ? `${key.slice(0, 7)}…${key.slice(-4)}` : '••••');

function imageRank(name: string) {
    const id = name.toLowerCase().split('/').pop() ?? '';
    const tiers = [/^gemini-nano-banana-3(?:-|$)/, /^gemini-nano-banana-2\.1(?:-|$)/, /^gpt-image-2\.6-/, /^gpt-image-2\.5-/, /^gpt-image-2(?:-|$)/];
    const tier = tiers.findIndex(pattern => pattern.test(id));
    if (tier >= 0) return tier;
    return /^(gpt-image-|imagen-|flux[.-])|^gemini-.*-image(?:-|$)|seedream|grok-imagine-image/.test(id) ? 5 : 6;
}

function AdminSettings() {
    const t = useTranslations('mcp');
    const settings = useSettingList();
    const models = useModelList();
    const update = useSetSetting();
    const value = (key: string) => settings.data?.find(item => item.key === key)?.value;
    const defaultModel = value(SettingKey.MCPDefaultModel) ?? '';
    const options = [...new Set([defaultModel, ...(models.data ?? []).map(model => model.name)].filter(Boolean))].sort((a, b) => imageRank(a) - imageRank(b) || a.localeCompare(b));
    const disabled = !settings.data || update.isPending;
    const save = (key: string, next: string) => update.mutate(
        { key, value: next },
        { onError: (error) => toast.error(t('settingsError'), { description: getApiErrorMessage(error) }) },
    );

    return <div className="flex min-w-0 flex-wrap items-center gap-x-6 gap-y-4">
        <div className="flex w-full items-center justify-between gap-4 md:w-auto">
            <label htmlFor="mcp-enabled" className="text-sm font-medium">{t('globalEnabled')}</label>
            <Switch id="mcp-enabled" checked={value(SettingKey.MCPEnabled) === 'true'} disabled={disabled}
                onCheckedChange={on => save(SettingKey.MCPEnabled, String(on))} />
        </div>
        <div className="flex w-full min-w-0 flex-wrap items-center gap-2 md:w-auto">
            <label htmlFor="mcp-model" className="text-sm font-medium">{t('fallbackModel')}</label>
            <Select value={defaultModel} disabled={disabled || models.isLoading}
                onValueChange={next => save(SettingKey.MCPDefaultModel, next)}>
                <SelectTrigger id="mcp-model" className="w-full min-w-0 rounded-xl text-sm md:w-72">
                    <SelectValue placeholder={t('fallbackModel')} />
                </SelectTrigger>
                <SelectContent>{options.map(name => <SelectItem key={name} value={name}>{name}</SelectItem>)}</SelectContent>
            </Select>
        </div>
        {(settings.isError || models.isError) && <p role="alert" className="text-sm text-destructive">{t('settingsError')}</p>}
    </div>;
}

/** 选当前账号自己的 Key；只在网页账号登录时挂载（API Key 登录不调用列表接口）。 */
function KeyPicker({ userId, value, onChange }: { userId?: number; value: string; onChange: (key: string) => void }) {
    const t = useTranslations('mcp');
    const keys = useAPIKeyList();
    const own = useMemo(() => (keys.data ?? []).filter((key) => key.enabled && (key.user_id === undefined || key.user_id === userId)), [keys.data, userId]);
    const current = own.find((key) => key.api_key === value) ?? own[0];
    useEffect(() => {
        const next = current?.api_key ?? '';
        if (next !== value) onChange(next);
    }, [current, value, onChange]);
    if (keys.isLoading) return <span className="text-xs text-muted-foreground">{t('loading')}</span>;
    if (own.length === 0) return <span className="text-xs text-muted-foreground">{t('noKey')}</span>;
    return <div className="flex w-full min-w-0 flex-col gap-2 sm:w-auto sm:flex-row sm:items-center"><span className="shrink-0 text-xs text-muted-foreground">{t('useKey')}</span>
        <Select value={current?.api_key ?? ''} onValueChange={onChange}><SelectTrigger aria-label={t('useKey')} className="w-full min-w-0 max-w-64 rounded-xl text-xs sm:w-64"><SelectValue /></SelectTrigger>
            <SelectContent>{own.map((key) => <SelectItem key={key.id} value={key.api_key}>{key.name || `#${key.id}`} · {maskKey(key.api_key)}</SelectItem>)}</SelectContent></Select></div>;
}

export function MCP() {
    // 切换周期保留数据，切换身份则重建页面，避免上个账号的统计或已选 Key 短暂露出。
    const viewer = useAuthStore(state => `${state.sessionId}:${state.user?.id}:${state.user?.role}`);
    return <MCPPage key={viewer} viewer={viewer} />;
}

function MCPPage({ viewer }: { viewer: string }) {
    const t = useTranslations('mcp');
    const user = useAuthStore((state) => state.user);
    const isAPIKeyAuth = useAuthStore((state) => state.isAPIKeyAuth);
    const token = useAuthStore((state) => state.token);
    const isAdmin = user?.role === 'admin';
    const [days, setDays] = useState<MCPRange>(7);
    const stats = useMCPStats(user?.id, days, viewer);
    const time = useActivityTime();
    const origin = useSyncExternalStore(subscribeOrigin, getOrigin, getServerOrigin);
    const [picked, setPicked] = useState('');
    const [copied, setCopied] = useState<'' | 'url' | 'config' | 'error'>('');
    const [showConfig, setShowConfig] = useState(false);
    const apiKey = (isAPIKeyAuth ? token : picked) || PLACEHOLDER_KEY;
    // API_BASE_URL 默认 '.'（同源）→ 用当前页面 origin；带路径或绝对地址（分域部署）时按它来，
    // 复制出去的是后端真地址，不会把面板自己的域名拼错。
    const url = mcpServerUrl(origin, API_BASE_URL);
    const config = (key: string) => JSON.stringify({ mcpServers: { moxia: { url, headers: { Authorization: `Bearer ${key}` } } } }, null, 2);
    const statsUnavailable = !user?.id;

    function openLogs(userId?: number) {
        const data = stats.data;
        if (!data) return;
        const startTime = data.starts[0];
        const endTime = startTime + data.starts.length * (data.bucket === 'hour' ? 3600 : 86400) - 1;
        useLogPresetStore.getState().setPreset({
            requestSource: 'mcp', userId, startTime, endTime,
            startDate: localDateInput(new Date(startTime * 1000)),
            endDate: localDateInput(new Date(endTime * 1000)),
        });
        useNavStore.getState().setActiveItem('log');
    }

    async function copy(kind: 'url' | 'config') {
        try { await navigator.clipboard.writeText(kind === 'url' ? url : config(apiKey)); setCopied(kind); }
        catch { setCopied('error'); }
    }
    const rangeLabel: Record<MCPRange, string> = { 1: t('range1'), 7: t('range7'), 30: t('range30') };
    const copyLabel = (kind: 'url' | 'config') => copied === kind ? t('copied') : copied === 'error' ? t('copyFailed') : t(kind === 'url' ? 'copyUrl' : 'copyConfig');

    return <div className="h-full overflow-x-hidden overflow-y-auto overscroll-contain pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4"><PageWrapper className="space-y-6">
        <section className={card}>
            <div className="flex flex-wrap items-center justify-between gap-4">
                <div className="flex min-w-0 flex-wrap items-center gap-3">
                    <div className="rounded-xl bg-muted p-2"><Plug className="size-5" /></div>
                    <h2 className="text-lg font-bold">{t('endpoint')}</h2>
                </div>
                {!isAPIKeyAuth && user && <KeyPicker userId={user.id} value={picked} onChange={setPicked} />}
            </div>
            {isAdmin && <AdminSettings />}
            <div className="min-w-0 overflow-hidden rounded-2xl" data-slot="code-region">
                <div className="flex flex-wrap items-center gap-2 p-4 font-mono text-xs">
                    <code title={url ? `${url}/sse` : undefined} className="w-full min-w-0 break-all text-sm font-medium sm:w-auto sm:flex-1">{url}</code>
                    <div className="flex w-full min-w-0 gap-2 sm:w-auto sm:shrink-0">
                        <Button size="sm" variant="secondary" className="min-w-0 flex-1 sm:flex-none" disabled={!url} onClick={() => copy('url')}>{copied === 'url' ? <Check className="size-3.5" /> : <Copy className="size-3.5" />}<span data-slot="state-stack"><span key={copyLabel('url')} data-state-label="">{copyLabel('url')}</span><span aria-hidden="true" data-ghost={t('copyUrl')} /><span aria-hidden="true" data-ghost={t('copied')} /><span aria-hidden="true" data-ghost={t('copyFailed')} /></span></Button>
                        <Button size="sm" className="min-w-0 flex-1 sm:flex-none" disabled={!url} onClick={() => copy('config')}>{copied === 'config' ? <Check className="size-3.5" /> : <Copy className="size-3.5" />}<span data-slot="state-stack"><span key={copyLabel('config')} data-state-label="">{copyLabel('config')}</span><span aria-hidden="true" data-ghost={t('copyConfig')} /><span aria-hidden="true" data-ghost={t('copied')} /><span aria-hidden="true" data-ghost={t('copyFailed')} /></span></Button>
                    </div>
                </div>
                <button type="button" aria-expanded={showConfig} aria-controls="mcp-config-json" onClick={() => setShowConfig(!showConfig)} className="flex min-h-11 w-full items-center justify-between gap-3 px-4 text-left text-xs font-medium text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring">
                    <span data-slot="state-stack"><span key={showConfig ? 'hide' : 'show'} data-state-label="">{t(showConfig ? 'hideConfig' : 'showConfig')}</span><span aria-hidden="true" data-ghost={t('showConfig')} /><span aria-hidden="true" data-ghost={t('hideConfig')} /></span>
                    <ChevronDown aria-hidden="true" className={`size-4 shrink-0 transition-transform duration-300 ease-enter motion-reduce:transition-none ${showConfig ? 'rotate-180' : ''}`} />
                </button>
                <div id="mcp-config-json" data-slot="accordion-content" data-state={showConfig ? 'open' : 'closed'} inert={!showConfig} className={`grid transition-[grid-template-rows] duration-300 ease-enter motion-reduce:transition-none ${showConfig ? 'grid-rows-[1fr]' : 'grid-rows-[0fr]'}`}>
                    <div className="min-h-0 overflow-hidden">
                        <pre className="min-w-0 max-w-full overflow-x-auto overscroll-x-contain px-4 pb-4 font-mono text-xs leading-relaxed"><code className="block w-max min-w-full pr-2">{config(apiKey === PLACEHOLDER_KEY ? PLACEHOLDER_KEY : maskKey(apiKey))}</code></pre>
                    </div>
                </div>
            </div>
        </section>
        <div aria-busy={stats.isPlaceholderData} className="space-y-6 transition-opacity aria-busy:opacity-75 motion-reduce:transition-none">
            <section className={card}>
                <div className="flex flex-wrap items-center justify-between gap-4">
                    <div className="flex items-center gap-3"><div className="rounded-xl bg-muted p-2"><ChartColumn className="size-5" /></div><div><h2 className="text-lg font-bold">{t(isAdmin ? 'usage' : 'ownUsage')}</h2></div></div>
                    {!statsUnavailable && <div className="inline-grid shrink-0 grid-flow-col auto-cols-fr rounded-xl bg-muted p-1" role="tablist" data-slot="seg-glide" style={{ '--seg-n': MCP_RANGES.length, '--seg-i': Math.max(0, MCP_RANGES.indexOf(days)), '--seg-radius': '0.5rem' } as CSSProperties}><span aria-hidden="true" data-seg-pill="" />{MCP_RANGES.map((range) => <button key={range} type="button" role="tab" aria-selected={days === range} onClick={() => setDays(range)} className={`min-h-11 whitespace-nowrap rounded-lg px-3 text-xs font-medium transition-colors md:min-h-8 ${days === range ? 'text-foreground' : 'text-muted-foreground'}`}>{rangeLabel[range]}</button>)}</div>}
                </div>
                {statsUnavailable ? <p className="text-sm text-muted-foreground">{t('statsUnavailableApiKey')}</p> : stats.isLoading ? <p className="text-sm text-muted-foreground">{t('loading')}</p> : stats.isError ? <p role="alert" className="text-sm text-destructive">{t('usageError')}</p> : stats.data &&
                    <Overview data={stats.data} />}
            </section>
            {!statsUnavailable && stats.data && <>
                <Breakdown data={stats.data} isAdmin={isAdmin} openLogs={openLogs} time={time} />
                <Failures failures={stats.data.failures} time={time} />
                <Recent recent={stats.data.recent} isAdmin={isAdmin} openLogs={openLogs} time={time} />
            </>}
        </div>
    </PageWrapper></div>;
}
