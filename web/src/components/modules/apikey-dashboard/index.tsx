'use client';

import { useTranslations } from 'next-intl';
import { useTheme } from 'next-themes';
import { toast } from '@/components/common/Toast';
import { useAPIKeyDashboardStats } from '@/api/endpoints/apikey';
import { getApiErrorMessage } from '@/api/error-message';
import { useAuthStore } from '@/api/endpoints/user';
import { useSettingStore } from '@/stores/setting';
import Logo from '@/components/modules/logo';
import { PageWrapper } from '@/components/common/PageWrapper';
import { CopyIconButton } from '@/components/common/CopyButton';
import { useCopyToClipboard } from '@uidotdev/usehooks';
import { useCallback } from 'react';
import type { JSX } from 'react';
import {
    ArrowDownToLine,
    ArrowUpFromLine,
    DollarSign,
    CheckCircle,
    XCircle,
    KeyRound,
    LogOut,
    Calendar,
    Wallet,
    Sun,
    Moon,
    Languages,
    Zap,
    Layers,
    Clock
} from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Progress } from '@/components/ui/progress';
import dayjs from 'dayjs';
import { NumberTicker } from '../../ui/number-ticker';

// 入场动效：白卡逐张 40ms 错峰（纯 CSS，不加 hook；减弱动效下整段关掉）。
const REVEAL_CLASS = 'animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] motion-reduce:animate-none';

export function APIKeyDashboard() {
    const t = useTranslations('apiKeyDashboard');
    const tUsage = useTranslations('usageReport');
    const { data, error, isPending, isError, refetch } = useAPIKeyDashboardStats();
    const { logout } = useAuthStore();
    const { theme, setTheme } = useTheme();
    const { locale, setLocale } = useSettingStore();
    const [, copyToClipboard] = useCopyToClipboard();

    const copyWithToast = useCallback(
        async (text: string, label: string) => {
            try {
                await copyToClipboard(text);
                toast.success(`${label} copied`);
                return true;
            } catch {
                toast.error(t('error'));
                return false;
            }
        },
        [copyToClipboard, t]
    );

    // 首次加载/换会话后的重取：先显示加载，不要拿「还没数据」冒充错误。
    if (isPending) {
        return (
            <div className="min-h-screen flex items-center justify-center bg-background">
                <Logo size={120} animate />
            </div>
        );
    }

    // 只有真的失败才给原因 + 退出/重试两个出口（错误原文按已知错误本地化）。
    if (isError || !data) {
        return (
            <div className="min-h-screen flex items-center justify-center px-6">
                <div className="w-full max-w-sm space-y-4 text-center">
                    <p className="text-destructive font-medium">{getApiErrorMessage(error, t('error'))}</p>
                    <div className="flex flex-col gap-2 sm:flex-row sm:justify-center">
                        <Button onClick={() => void refetch()} className="rounded-xl">
                            {tUsage('retry')}
                        </Button>
                        <Button onClick={logout} variant="outline" className="rounded-xl">
                            {t('logout')}
                        </Button>
                    </div>
                </div>
            </div>
        );
    }

    const { stats, info } = data;

    // Quota calculations
    const usedCost = stats.total_cost.raw;
    const maxCost = info.max_cost || 0;

    // Expiry calculations
    const expireAt = info.expire_at ? dayjs.unix(info.expire_at) : null;
    const isExpired = expireAt ? expireAt.isBefore(dayjs()) : false;
    const daysUntilExpire = expireAt ? expireAt.diff(dayjs(), 'day') : null;

    const supportedModels = info.supported_models
        ? info.supported_models
            .split(',')
            .map((m) => m.trim())
            .filter(Boolean)
        : [];

    const supportedModelButtons: JSX.Element[] = supportedModels.map((model) => (
        <Button
            key={model}
            variant="secondary"
            size="sm"
            data-compact="true"
            className="h-8 rounded-lg px-3 text-sm transition-colors hover:bg-primary hover:text-primary-foreground max-sm:min-h-0 max-sm:min-w-0"
            onClick={() => void copyWithToast(model, model)}
        >
            <span className="min-w-0 truncate">{model}</span>
        </Button>
    ));

    const toggleTheme = () => setTheme(theme === 'dark' ? 'light' : 'dark');
    const toggleLanguage = () => {
        if (locale === 'zh_hans') setLocale('zh_hant');
        else if (locale === 'zh_hant') setLocale('en');
        else setLocale('zh_hans');
    };

    return (
        <div className="mx-auto max-w-6xl px-3 md:px-6 xl:max-w-7xl">
            {/* Header - Consistent with app.tsx */}
            <header className="my-6 flex items-center gap-2 px-2">
                <Logo size={48} />
                <h1 className="ml-2 flex-1 truncate text-2xl font-bold tracking-tight">Moxia</h1>
                <div className="flex items-center gap-2">
                    <Button variant="ghost" size="icon" data-compact="true" onClick={toggleTheme} className="rounded-xl hover:bg-accent max-sm:min-h-11 max-sm:min-w-11">
                        <Sun className="size-4 rotate-0 scale-100 transition-all dark:-rotate-90 dark:scale-0" />
                        <Moon className="absolute size-4 rotate-90 scale-0 transition-all dark:rotate-0 dark:scale-100" />
                    </Button>
                    <Button variant="ghost" size="icon" data-compact="true" onClick={toggleLanguage} className="rounded-xl hover:bg-accent max-sm:min-h-11 max-sm:min-w-11">
                        <Languages className="size-4" />
                    </Button>
                    <div className="w-px h-6 bg-border mx-1" />
                    <Button variant="ghost" size="icon" data-compact="true" onClick={logout} className="rounded-xl hover:bg-destructive/10 hover:text-destructive max-sm:min-h-11 max-sm:min-w-11">
                        <LogOut className="size-4" />
                    </Button>
                </div>
            </header>

            <main className="mb-10">
                <PageWrapper className="space-y-6">
                    {/* Hero: Identity + Limits */}
                    <section className="overflow-hidden rounded-3xl border bg-card">
                        <div className="grid grid-cols-4 md:grid-cols-8 [&>*]:col-span-4 [&>*]:min-w-0">
                            {/* Left: Key Info */}
                            <div className="p-6 md:p-8 flex flex-col relative">
                                <KeyRound aria-hidden="true" className="pointer-events-none absolute top-6 right-6 h-27 w-27 text-muted-foreground/10" />
                                <h2 className="text-2xl font-bold truncate pr-16">{info.name}</h2>
                                <div data-slot="code-region" className="mt-4 flex min-w-0 items-center gap-2 rounded-xl p-3">
                                    <code className="min-w-0 flex-1 truncate font-mono text-sm">
                                        {info.api_key.slice(0, 11)}********{info.api_key.slice(-4)}
                                    </code>
                                    <CopyIconButton
                                        data-compact="true"
                                        text={info.api_key}
                                        className="flex size-7 shrink-0 items-center justify-center rounded-lg bg-primary/10 leading-none text-primary transition-all hover:bg-primary hover:text-primary-foreground active:scale-95 max-sm:min-h-0 max-sm:min-w-0"
                                        copyIconClassName="size-3.5"
                                        checkIconClassName="size-3.5"
                                    />
                                </div>
                                {/* Expiry & Quota inline */}
                                <div className="mt-auto pt-6 text-sm">
                                    <div className="flex items-center justify-between">
                                        <span className="flex items-center gap-2 text-muted-foreground"><Calendar className="w-4 h-4" />{t('expireAt')}</span>
                                        {expireAt ? (
                                            <span className={`font-medium ${isExpired ? 'text-destructive' : ''}`}>
                                                {expireAt.format('YYYY-MM-DD')}
                                                {!isExpired && daysUntilExpire !== null && <span className="ml-2 text-xs bg-secondary px-2 py-0.5 rounded-full">{daysUntilExpire} {t('daysLeft')}</span>}
                                                {isExpired && <span className="ml-2 text-xs bg-destructive/10 text-destructive px-2 py-0.5 rounded-full">{t('expired')}</span>}
                                            </span>
                                        ) : (
                                            <span className="font-medium">{t('neverExpire')}</span>
                                        )}
                                    </div>
                                </div>
                            </div>
                            {/* Right: Quota visual */}
                            <div className="relative flex flex-col justify-center bg-surface-region p-6 md:p-8">
                                <Wallet aria-hidden="true" className="pointer-events-none absolute top-6 right-6 h-27 w-27 text-muted-foreground/10" />
                                <div className="text-lg text-muted-foreground uppercase tracking-wider mb-2">{t('totalCost')}</div>
                                <div className="flex min-w-0 items-baseline text-6xl font-bold text-chart-1">
                                    <NumberTicker value={stats.total_cost.formatted.value} />
                                    <span className="text-lg font-normal text-muted-foreground ml-1">{stats.total_cost.formatted.unit}</span>
                                </div>
                                {maxCost > 0 && (
                                    <div className="mt-4">
                                        <Progress value={Math.min(100, (usedCost / maxCost) * 100)} className="h-4 *:data-[slot=progress-indicator]:bg-chart-1" />
                                        <div className="flex justify-between text-sm text-muted-foreground mt-1">
                                            <span>0</span>
                                            <span>{maxCost.toFixed(2)} $</span>
                                        </div>
                                    </div>
                                )}
                            </div>
                        </div>
                    </section>

                    {/* Row 2: Request Health */}
                    <div className="grid grid-cols-4 gap-4 md:grid-cols-8 [&>*]:col-span-2 [&>*]:min-w-0">
                        <div className={`rounded-2xl border bg-card p-5 ${REVEAL_CLASS}`} style={{ animationDelay: '0ms' }}>
                            <div className="mb-3 flex items-center gap-2 text-xs text-muted-foreground">
                                <CheckCircle className="size-4 text-chart-2" />
                                {t('successRequests')}
                            </div>
                            <div className="flex min-w-0 items-baseline text-2xl font-bold">
                                <NumberTicker value={stats.request_success.formatted.value} />
                                <span className="ml-1 shrink-0 text-sm font-normal text-muted-foreground">{stats.request_success.formatted.unit}</span>
                            </div>
                        </div>

                        <div className={`rounded-2xl border bg-card p-5 ${REVEAL_CLASS}`} style={{ animationDelay: '40ms' }}>
                            <div className="mb-3 flex items-center gap-2 text-xs text-muted-foreground">
                                <XCircle className="size-4 text-destructive" />
                                {t('failedRequests')}
                            </div>
                            <div className="flex min-w-0 items-baseline text-2xl font-bold">
                                <NumberTicker value={stats.request_failed.formatted.value} />
                                <span className="ml-1 shrink-0 text-sm font-normal text-muted-foreground">{stats.request_failed.formatted.unit}</span>
                            </div>
                        </div>

                        <div className={`rounded-2xl border bg-card p-5 ${REVEAL_CLASS}`} style={{ animationDelay: '80ms' }}>
                            <div className="mb-3 flex items-center gap-2 text-xs text-muted-foreground">
                                <Zap className="size-4 text-chart-4" />
                                {t('requestCount')}
                            </div>
                            <div className="flex min-w-0 items-baseline text-2xl font-bold">
                                <NumberTicker value={stats.request_count.formatted.value} />
                                <span className="ml-1 shrink-0 text-sm font-normal text-muted-foreground">{stats.request_count.formatted.unit}</span>
                            </div>
                        </div>

                        <div className={`rounded-2xl border bg-card p-5 ${REVEAL_CLASS}`} style={{ animationDelay: '120ms' }}>
                            <div className="mb-3 flex items-center gap-2 text-xs text-muted-foreground">
                                <Clock className="size-4 text-chart-5" />
                                {t('timeConsumed')}
                            </div>
                            <div className="flex min-w-0 items-baseline text-2xl font-bold">
                                <NumberTicker value={stats.wait_time.formatted.value} />
                                <span className="ml-1 shrink-0 text-sm font-normal text-muted-foreground">{stats.wait_time.formatted.unit}</span>
                            </div>
                        </div>
                    </div>

                    {/* Row 3: Token & Cost breakdown */}
                    <div className="grid grid-cols-4 gap-4 md:grid-cols-8 [&>*]:col-span-4 [&>*]:min-w-0">
                        {/* Token breakdown */}
                        <div className={`rounded-2xl border bg-card p-6 ${REVEAL_CLASS}`} style={{ animationDelay: '0ms' }}>
                            <div className="flex items-center gap-2 mb-4">
                                <Zap className="w-5 h-5 text-chart-4" />
                                <span className="font-semibold">{t('totalToken')}</span>
                                <span className="ml-auto flex min-w-0 items-baseline text-2xl font-bold"><NumberTicker value={stats.total_token.formatted.value} /><span className="ml-1 shrink-0 text-sm font-normal text-muted-foreground">{stats.total_token.formatted.unit}</span></span>
                            </div>
                            <div data-slot="region" className="grid grid-cols-4 gap-4 rounded-2xl bg-surface-region p-4 [&>*]:col-span-2 [&>*]:min-w-0">
                                <div>
                                    <div className="flex items-center gap-1.5 text-xs text-muted-foreground mb-1"><ArrowDownToLine className="w-3.5 h-3.5" />{t('inputTokens')}</div>
                                    <div className="flex min-w-0 items-baseline text-lg font-semibold"><NumberTicker value={stats.input_token.formatted.value} /><span className="ml-1 shrink-0 text-xs font-normal text-muted-foreground">{stats.input_token.formatted.unit}</span></div>
                                </div>
                                <div>
                                    <div className="flex items-center gap-1.5 text-xs text-muted-foreground mb-1"><ArrowUpFromLine className="w-3.5 h-3.5" />{t('outputTokens')}</div>
                                    <div className="flex min-w-0 items-baseline text-lg font-semibold"><NumberTicker value={stats.output_token.formatted.value} /><span className="ml-1 shrink-0 text-xs font-normal text-muted-foreground">{stats.output_token.formatted.unit}</span></div>
                                </div>
                            </div>
                        </div>
                        {/* Cost breakdown */}
                        <div className={`rounded-2xl border bg-card p-6 ${REVEAL_CLASS}`} style={{ animationDelay: '40ms' }}>
                            <div className="flex items-center gap-2 mb-4">
                                <DollarSign className="w-5 h-5 text-chart-1" />
                                <span className="font-semibold">{t('totalCost')}</span>
                                <span className="ml-auto flex min-w-0 items-baseline text-2xl font-bold"><NumberTicker value={stats.total_cost.formatted.value} /><span className="ml-1 shrink-0 text-sm font-normal text-muted-foreground">{stats.total_cost.formatted.unit}</span></span>
                            </div>
                            <div data-slot="region" className="grid grid-cols-4 gap-4 rounded-2xl bg-surface-region p-4 [&>*]:col-span-2 [&>*]:min-w-0">
                                <div>
                                    <div className="flex items-center gap-1.5 text-xs text-muted-foreground mb-1"><ArrowDownToLine className="w-3.5 h-3.5" />{t('inputCost')}</div>
                                    <div className="flex min-w-0 items-baseline text-lg font-semibold"><NumberTicker value={stats.input_cost.formatted.value} /><span className="ml-1 shrink-0 text-xs font-normal text-muted-foreground">{stats.input_cost.formatted.unit}</span></div>
                                </div>
                                <div>
                                    <div className="flex items-center gap-1.5 text-xs text-muted-foreground mb-1"><ArrowUpFromLine className="w-3.5 h-3.5" />{t('outputCost')}</div>
                                    <div className="flex min-w-0 items-baseline text-lg font-semibold"><NumberTicker value={stats.output_cost.formatted.value} /><span className="ml-1 shrink-0 text-xs font-normal text-muted-foreground">{stats.output_cost.formatted.unit}</span></div>
                                </div>
                            </div>
                        </div>
                    </div>

                    {/* Supported Models */}
                    {info.supported_models && info.supported_models.trim().length > 0 && (
                        <div className={`rounded-2xl border bg-card p-6 ${REVEAL_CLASS}`} style={{ animationDelay: '80ms' }}>
                            <div className="flex items-center gap-2 mb-4">
                                <Layers className="w-5 h-5 text-chart-3" />
                                <span className="font-semibold">{t('supportedModels')}</span>
                            </div>
                            <div className="flex flex-wrap gap-2">
                                {supportedModelButtons}
                            </div>
                        </div>
                    )}
                </PageWrapper>
            </main>
        </div>
    );
}
