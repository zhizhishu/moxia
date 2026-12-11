'use client';

/** 凭据脱敏管理页 (CosyRedactGateway)：全局设置、渠道定制、合成样本往返测试。
 *  脱敏只改应用层 body 文本，TLS/header 指纹、claude/codex CLI shape 与普通渠道 UA 保持原样。 */

import { useState } from 'react';
import { useTranslations } from 'next-intl';
import { ChevronRight, Eye, EyeOff, FlaskConical, Loader2, ShieldCheck } from 'lucide-react';
import { PageWrapper } from '@/components/common/PageWrapper';
import { Switch } from '@/components/ui/switch';
import { Button } from '@/components/ui/button';
import { useSettingList, useSetSetting, SettingKey } from '@/api/endpoints/setting';
import { apiClient } from '@/api/client';
import { getApiErrorMessage } from '@/api/error-message';
import { toast } from '@/components/common/Toast';
import { cn } from '@/lib/utils';
import { ChannelRedactCard } from './ChannelRedactCard';
import { DetectorPicker } from './DetectorPicker';
import { normalizeFlags, resolveFlags } from './flags';

/** 全局设置卡: 总闸 + 默认检测器 + 提示注入 */
function RedactGlobalCard() {
    const t = useTranslations('redact');
    const { data: settings } = useSettingList();
    const setSetting = useSetSetting();
    // 保护范围是说明性内容：默认收起，点开才播一次 0fr→1fr（收起立即卸载，不再撑高）。
    const [scopeOpen, setScopeOpen] = useState(false);
    const [scopeRevealed, setScopeRevealed] = useState(false);

    const valueOf = (key: string, fallback: string) =>
        settings?.find((s) => s.key === key)?.value ?? fallback;

    const masterEnabled = valueOf(SettingKey.RedactEnabled, 'false') === 'true';
    const noticeEnabled = valueOf(SettingKey.RedactNoticeEnabled, 'true') === 'true';
    // 空串 = 全部七个（后端语义）：显示时先翻成七个字母，别让“全开”看起来像“全关”。
    const storedDefaultFlags = normalizeFlags(valueOf(SettingKey.RedactDefaultFlags, 'HPSIBEG'));
    const defaultFlags = resolveFlags(storedDefaultFlags);

    // 复用现有 setting mutation 钩子, 在调用点补保存反馈; 钩子自身只写日志, 不重复弹 toast。
    const update = (key: string, value: string) =>
        setSetting.mutate(
            { key, value },
            {
                onSuccess: () => toast.success(t('toast.saved')),
                onError: (e) =>
                    toast.error(t('toast.saveFailed'), {
                        description: getApiErrorMessage(e),
                    }),
            }
        );

    return (
        <div className="rounded-3xl border border-border bg-card p-4 sm:p-6">
            <div className="flex min-w-0 items-center gap-3">
                <ShieldCheck className="size-5 shrink-0 text-muted-foreground" aria-hidden="true" />
                <h2 className="min-w-0 truncate text-sm font-semibold text-foreground">{t('global.title')}</h2>
            </div>

            <div className="mt-6 space-y-4">
                <div data-slot="region" className="min-w-0 rounded-2xl bg-surface-region p-4">
                    <div className="flex min-w-0 items-center justify-between gap-4">
                        <p className="min-w-0 text-sm font-medium text-foreground" title={t('global.masterHint')}>{t('global.master')}</p>
                        <Switch
                            checked={masterEnabled}
                            onCheckedChange={(v) => update(SettingKey.RedactEnabled, String(v))}
                            disabled={setSetting.isPending}
                        />
                    </div>
                </div>

                <div data-slot="region" className="min-w-0 rounded-2xl bg-surface-region p-4">
                    <div className="flex min-w-0 items-center justify-between gap-4">
                        <p className="min-w-0 text-sm font-medium text-foreground" title={t('global.noticeHint')}>{t('global.notice')}</p>
                        <Switch
                            checked={noticeEnabled}
                            onCheckedChange={(v) => update(SettingKey.RedactNoticeEnabled, String(v))}
                            disabled={setSetting.isPending}
                        />
                    </div>
                </div>

                <div data-slot="region" className="min-w-0 rounded-2xl bg-surface-region p-4">
                    <p className="min-w-0 text-sm font-medium text-foreground" title={t('global.defaultFlagsHint')}>{t('global.defaultFlags')}</p>
                    <div className="mt-2">
                        <DetectorPicker
                            flags={defaultFlags}
                            scope="global"
                            disabled={setSetting.isPending}
                            onChange={(next) => update(SettingKey.RedactDefaultFlags, next)}
                        />
                    </div>
                    <p className="mt-2 text-xs leading-5 text-muted-foreground">
                        {storedDefaultFlags === ''
                            ? t('global.allDetectors')
                            : t('global.selectedFlags', { flags: defaultFlags })}
                    </p>
                </div>
            </div>

            <div className="mt-4 min-w-0">
                <button
                    type="button"
                    aria-expanded={scopeOpen}
                    onClick={() => {
                        setScopeOpen((current) => !current);
                        setScopeRevealed(true);
                    }}
                    className="flex min-h-10 w-full min-w-0 items-center gap-2 rounded-lg text-left text-xs font-medium leading-5 text-muted-foreground transition-colors hover:text-foreground max-sm:min-h-11"
                >
                    <ChevronRight
                        className={cn(
                            'size-4 shrink-0 transition-transform motion-reduce:transition-none',
                            scopeOpen ? 'rotate-90 duration-[280ms] ease-enter' : 'duration-[180ms] ease-exit',
                        )}
                        aria-hidden="true"
                    />
                    <span className="min-w-0 flex-1 truncate">{t('global.scopeTitle')}</span>
                </button>
                {scopeOpen ? (
                    <div
                        onAnimationEnd={(event) => { if (event.target === event.currentTarget) setScopeRevealed(false); }}
                        className={cn('grid min-w-0 grid-rows-[1fr]', scopeRevealed && 'animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none')}
                    >
                        <div className={cn('min-h-0 min-w-0', scopeRevealed && 'overflow-hidden')}>
                            <ul className="space-y-2 pb-2 pl-6 text-xs leading-5 text-muted-foreground">
                                <li>{t('global.scopeProtected')}</li>
                                <li>{t('global.scopeUnprotected')}</li>
                                <li>{t('global.scopeBypass')}</li>
                            </ul>
                        </div>
                    </div>
                ) : null}
            </div>
        </div>
    );
}

interface RedactTestResult {
    redacted: string;
    restored: string;
    count: number;
}

/** 测试卡: 合成样本往返验证 */
function RedactTestCard() {
    const t = useTranslations('redact');
    const [text, setText] = useState('我的邮箱是 a@example.com，手机 13812345678，密钥 sk-proj-abc123def456ghi789');
    const [flags, setFlags] = useState('');
    const [result, setResult] = useState<RedactTestResult | null>(null);
    const [error, setError] = useState<string | null>(null);
    const [testing, setTesting] = useState(false);

    const runTest = async () => {
        setTesting(true);
        setError(null);
        setResult(null);
        try {
            const res = await apiClient.post<RedactTestResult>('/api/v1/redact/test', {
                text,
                flags,
            });
            setResult(res);
        } catch (e) {
            setError(getApiErrorMessage(e));
        } finally {
            setTesting(false);
        }
    };

    const runLabel = testing ? t('test.running') : t('test.run');

    return (
        <div className="rounded-3xl border border-border bg-card p-4 sm:p-6">
            <div className="flex min-w-0 items-center gap-3">
                <FlaskConical className="size-5 shrink-0 text-muted-foreground" aria-hidden="true" />
                <h2 className="min-w-0 truncate text-sm font-semibold text-foreground">{t('test.title')}</h2>
            </div>

            <div className="mt-6 space-y-4">
                <textarea
                    value={text}
                    onChange={(e) => setText(e.target.value)}
                    rows={3}
                    className="w-full resize-none rounded-xl border border-input bg-background px-3 py-2 text-sm text-foreground placeholder:text-muted-foreground"
                    placeholder={t('test.placeholder')}
                />
                <div className="flex min-w-0 flex-wrap items-center gap-2">
                    <input
                        value={flags}
                        onChange={(e) => setFlags(normalizeFlags(e.target.value))}
                        className="h-9 w-32 rounded-xl border border-input bg-background px-3 text-sm text-foreground"
                        placeholder={t('test.flagsPlaceholder')}
                    />
                    <span className="min-w-0 text-xs leading-5 text-muted-foreground">{t('test.flagsHint')}</span>
                </div>
                <div className="flex flex-wrap items-center gap-2">
                    {/* 状态栈锁宽：运行 / 测试中… 两个标签都是幽灵，按钮宽度不跳。 */}
                    <Button onClick={runTest} disabled={testing || text.trim() === ''}>
                        {testing
                            ? <Loader2 className="size-4 animate-spin motion-reduce:animate-none" aria-hidden="true" />
                            : <FlaskConical className="size-4" aria-hidden="true" />}
                        <span data-slot="state-stack">
                            <span key={runLabel} data-state-label="">{runLabel}</span>
                            <span aria-hidden="true" data-ghost={t('test.run')} />
                            <span aria-hidden="true" data-ghost={t('test.running')} />
                        </span>
                    </Button>
                </div>

                {error && (
                    <p role="alert" className="rounded-xl border border-destructive/30 bg-destructive/5 px-3 py-2 text-sm leading-5 text-destructive [overflow-wrap:anywhere]">
                        {error}
                    </p>
                )}
                {result && (
                    <div className="space-y-4 animate-[reveal-in_240ms_var(--motion-enter-ease)] motion-reduce:animate-none">
                        <div className="min-w-0">
                            <p className="flex items-center gap-1 text-xs font-medium text-muted-foreground">
                                <EyeOff className="size-3.5 shrink-0" aria-hidden="true" />
                                {t('test.upstreamSees')} ({t('test.count', { count: result.count })})
                            </p>
                            <p data-slot="code-region" className="mt-2 min-w-0 whitespace-pre-wrap break-words rounded-2xl p-4 font-mono text-xs leading-5 text-foreground [overflow-wrap:anywhere]">{result.redacted}</p>
                        </div>
                        <div className="min-w-0">
                            <p className="flex items-center gap-1 text-xs font-medium text-muted-foreground">
                                <Eye className="size-3.5 shrink-0" aria-hidden="true" />
                                {t('test.clientSees')}
                            </p>
                            <p data-slot="code-region" className="mt-2 min-w-0 whitespace-pre-wrap break-words rounded-2xl p-4 font-mono text-xs leading-5 text-foreground [overflow-wrap:anywhere]">{result.restored}</p>
                        </div>
                    </div>
                )}
            </div>
        </div>
    );
}

export function Redact() {
    return (
        <div className="h-full min-h-0 overflow-y-auto overscroll-contain rounded-t-3xl">
            <div className="space-y-6 pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4">
                <PageWrapper className="grid grid-cols-4 items-start gap-4 md:grid-cols-8 md:gap-6 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 lg:[&>*]:col-span-6">
                    <RedactGlobalCard />
                    <RedactTestCard />
                </PageWrapper>
                <ChannelRedactCard />
            </div>
        </div>
    );
}
