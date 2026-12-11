import { useMemo } from 'react';
import { Clock, Database, Globe, HelpCircle, Shield, X } from 'lucide-react';
import { Input } from '@/components/ui/input';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/animate-ui/components/animate/tooltip';
import { toast } from '@/components/common/Toast';
import { SettingKey } from '@/api/endpoints/setting';
import { SystemCard } from './SectionPrimitives';
import type { SystemContext } from './useSystemActions';

// 与后端 model.StatsKeepPeriodMaxDays 一致：0 = 永久，上限约 100 年。
const STATS_KEEP_PERIOD_MAX_DAYS = 36500;

export function useNetworkSection(context: SystemContext) {
    const { t, className, proxyUrl, setProxyUrl, initialProxyUrl,
        trustedProxies, setTrustedProxies, initialTrustedProxies,
        statsSaveInterval, setStatsSaveInterval, initialStatsSaveInterval,
        statsKeepPeriod, setStatsKeepPeriod, initialStatsKeepPeriod,
        corsAllowOrigins, setCorsAllowOrigins, initialCorsAllowOrigins,
        corsInputValue, setCorsInputValue, handleSave, setSetting } = context;
    const corsAllowOriginsList = useMemo(() => {
        const value = corsAllowOrigins.trim();
        if (!value) return [];
        if (value === '*') return ['*'];
        return Array.from(new Set(
            value.split(/[,\n，]/).map(item => item.trim()).filter(Boolean)
        ));
    }, [corsAllowOrigins]);
    const corsAllowOriginsDisplay = useMemo(
        () => (corsAllowOriginsList.length > 0 ? corsAllowOriginsList.join(', ') : t('corsAllowOrigins.hint')),
        [corsAllowOriginsList, t]
    );
    const saveCorsAllowOrigins = (origins: string[]) => {
        const normalizedOrigins = Array.from(new Set(origins.map(origin => origin.trim()).filter(Boolean)));
        const normalizedValue = normalizedOrigins.includes('*') ? '*' : normalizedOrigins.join(',');
        setCorsAllowOrigins(normalizedValue);
        handleSave(SettingKey.CORSAllowOrigins, normalizedValue, initialCorsAllowOrigins.current);
    };
    const handleAddCorsOrigin = () => {
        const newOrigins = Array.from(new Set(corsInputValue.split(/[,\n，]/).map(item => item.trim()).filter(Boolean)));
        if (newOrigins.length === 0) return;
        if (newOrigins.includes('*')) {
            saveCorsAllowOrigins(['*']);
            setCorsInputValue('');
            return;
        }
        const base = corsAllowOriginsList.includes('*') ? [] : corsAllowOriginsList;
        const merged = Array.from(new Set([...base, ...newOrigins]));
        saveCorsAllowOrigins(merged);
        setCorsInputValue('');
    };
    const handleRemoveCorsOrigin = (originToRemove: string) => {
        const nextOrigins = corsAllowOriginsList.filter(origin => origin !== originToRemove);
        saveCorsAllowOrigins(nextOrigins);
    };
    // 保留天数与日志保存天数分开存：非整数/越界直接回到已确认值并提示，合法值归一再保存。
    const saveStatsKeepPeriod = () => {
        const rawValue = statsKeepPeriod.trim();
        const numericValue = Number(rawValue);
        if (!rawValue || !Number.isInteger(numericValue) || numericValue < 0 || numericValue > STATS_KEEP_PERIOD_MAX_DAYS) {
            setStatsKeepPeriod(initialStatsKeepPeriod.current);
            toast.error(t('statsKeepPeriod.invalid'));
            return;
        }
        const normalizedValue = String(numericValue);
        setStatsKeepPeriod(normalizedValue);
        if (normalizedValue === initialStatsKeepPeriod.current || setSetting.isPending) return;
        setSetting.mutate({ key: SettingKey.StatsKeepPeriod, value: normalizedValue }, {
            onSuccess: () => {
                initialStatsKeepPeriod.current = normalizedValue;
                toast.success(t('saved'));
            },
            onError: () => {
                // 失败回到已确认值：统计保留期是长期设置，留着没保存的数字容易被误读成已生效。
                setStatsKeepPeriod(initialStatsKeepPeriod.current);
                toast.error(t('saveFailed'));
            },
        });
    };
    const networkCard = (
        <SystemCard key="network" icon={Globe} title={t('sections.network')} className={className}>
            <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
                <div className="flex min-w-0 items-center gap-3">
                    <Globe className="h-5 w-5 shrink-0 text-muted-foreground" />
                    <span className="min-w-0 text-sm font-medium">{t('proxyUrl.label')}</span>
                </div>
                <Input
                    value={proxyUrl}
                    onChange={(e) => setProxyUrl(e.target.value)}
                    onBlur={() => handleSave('proxy_url', proxyUrl, initialProxyUrl.current)}
                    placeholder={t('proxyUrl.placeholder')}
                    className="w-full rounded-xl sm:w-48"
                />
            </div>
            <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
                <div className="flex min-w-0 items-start gap-3">
                    <Shield className="mt-0.5 h-5 w-5 shrink-0 text-muted-foreground" />
                    <div className="flex min-w-0 flex-col">
                        <span className="min-w-0 text-sm font-medium">{t('trustedProxies.label')}</span>
                        <span className="text-xs text-muted-foreground">{t('trustedProxies.description')}</span>
                    </div>
                </div>
                <Input
                    value={trustedProxies}
                    onChange={(e) => setTrustedProxies(e.target.value)}
                    onBlur={() => handleSave('trusted_proxies', trustedProxies, initialTrustedProxies.current)}
                    placeholder={t('trustedProxies.placeholder')}
                    className="w-full rounded-xl sm:w-48"
                />
            </div>
            <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
                <div className="flex min-w-0 items-center gap-3">
                    <Shield className="h-5 w-5 shrink-0 text-muted-foreground" />
                    <span className="min-w-0 text-sm font-medium">{t('corsAllowOrigins.label')}</span>
                    <TooltipProvider>
                        <Tooltip>
                            <TooltipTrigger asChild>
                                <HelpCircle className="size-4 text-muted-foreground cursor-help" />
                            </TooltipTrigger>
                            <TooltipContent>
                                {t('corsAllowOrigins.hint')}
                                <br />
                                {t('corsAllowOrigins.example')}
                            </TooltipContent>
                        </Tooltip>
                    </TooltipProvider>
                </div>
                <Popover>
                    <PopoverTrigger asChild>
                        <button
                            type="button"
                            className="border-input focus-visible:border-ring focus-visible:ring-ring/50 min-h-9 w-full rounded-xl border bg-transparent px-3 py-2 text-left text-sm shadow-xs outline-none transition-[color,box-shadow] focus-visible:ring-[3px] sm:w-48"
                            title={corsAllowOriginsDisplay}
                        >
                            <span className={`block overflow-hidden text-ellipsis whitespace-nowrap ${corsAllowOriginsList.length === 0 ? 'text-muted-foreground' : ''}`}>
                                {corsAllowOriginsDisplay}
                            </span>
                        </button>
                    </PopoverTrigger>
                    <PopoverContent className="w-[min(18rem,calc(100vw-1rem))] max-w-[calc(100vw-1rem)] space-y-2 rounded-3xl bg-card p-3">
                        <Input
                            value={corsInputValue}
                            onChange={(e) => setCorsInputValue(e.target.value)}
                            onKeyDown={(e) => {
                                if (e.key === 'Enter') {
                                    e.preventDefault();
                                    handleAddCorsOrigin();
                                }
                            }}
                            placeholder={t('corsAllowOrigins.example')}
                            className="h-9 rounded-xl"
                            autoFocus
                        />
                        <div className="max-h-48 space-y-1 overflow-y-auto">
                            {corsAllowOriginsList.length > 0 && corsAllowOriginsList.map((origin) => (
                                <div key={origin} className="flex min-w-0 items-center justify-between gap-2 rounded-xl border border-border/60 px-3 py-2">
                                    <span className="min-w-0 break-all text-xs leading-5">{origin}</span>
                                    <button
                                        type="button"
                                        data-compact="true"
                                        onClick={() => handleRemoveCorsOrigin(origin)}
                                        className="inline-flex size-7 shrink-0 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-muted hover:text-destructive"
                                        aria-label={`remove ${origin}`}
                                    >
                                        <X className="size-4" />
                                    </button>
                                </div>
                            ))}
                        </div>
                    </PopoverContent>
                </Popover>
            </div>
        </SystemCard>
    );
    const statsCard = (
        <SystemCard key="stats" icon={Clock} title={t('sections.stats')} className={className}>
            <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
                <div className="flex min-w-0 items-center gap-3">
                    <Clock className="h-5 w-5 shrink-0 text-muted-foreground" />
                    <span className="min-w-0 text-sm font-medium">{t('statsSaveInterval.label')}</span>
                </div>
                <Input
                    type="number"
                    value={statsSaveInterval}
                    onChange={(e) => setStatsSaveInterval(e.target.value)}
                    onBlur={() => handleSave('stats_save_interval', statsSaveInterval, initialStatsSaveInterval.current)}
                    placeholder={t('statsSaveInterval.placeholder')}
                    className="w-full rounded-xl sm:w-48"
                />
            </div>
            <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
                <div className="flex min-w-0 items-start gap-3">
                    <Database className="mt-0.5 h-5 w-5 shrink-0 text-muted-foreground" />
                    <div className="flex min-w-0 flex-col">
                        <span className="min-w-0 text-sm font-medium">{t('statsKeepPeriod.label')}</span>
                        <span className="text-xs text-muted-foreground">{t('statsKeepPeriod.description')}</span>
                    </div>
                </div>
                <Input
                    type="number"
                    min="0"
                    max={STATS_KEEP_PERIOD_MAX_DAYS}
                    step="1"
                    value={statsKeepPeriod}
                    onChange={(e) => setStatsKeepPeriod(e.target.value)}
                    onBlur={saveStatsKeepPeriod}
                    placeholder={t('statsKeepPeriod.placeholder')}
                    aria-label={t('statsKeepPeriod.label')}
                    className="w-full rounded-xl sm:w-48"
                />
            </div>
        </SystemCard>
    );
    return { networkCard, statsCard };
}
