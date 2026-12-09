'use client';

import { useEffect, useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import { Gauge } from 'lucide-react';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { Button } from '@/components/ui/button';
import { useSettingList, useSetSetting, SettingKey } from '@/api/endpoints/setting';
import { toast } from '@/components/common/Toast';
import { cn } from '@/lib/utils';

// 「请求次数限制」全站默认卡（next-1129b 第 2 件，示意 user-rpm-ui-1129/mock1-settings-card.html）。
//
// 口径是用户原话的 **N 分钟最多 M 次**，不是 RPM：这一层作用在下游调用方，鉴权之后、
// 渠道闸之前判定，超限 429 + Retry-After。三层配置里这里是「全站默认」那一层：
//   用户独立限速（用户弹窗的 RPM / TPM / 成功次数）> 方案（方案页行内两列）> 全站默认（这张卡）。
// 这张卡的开关只管后两层：关掉后方案覆盖与全站默认一律不计数、不拒绝；用户自己开了独立
// 限速的人不受它影响（后端 resolveRequestLimit 先判用户层，Track 2）。以上都在渠道限额之前
// 判定，不替代渠道 RPM / TPM 限额。
// 0 = 不限；后端 Setting.Validate 拒绝负数与越界值，前端这边先按同一套范围拦一道。

/** settings 值（user_request_limit）的形状，与后端 model.RequestLimitConfig 一一对应。 */
export interface RequestLimitConfig {
    enabled: boolean;
    window_minutes: number;
    max_requests: number;
    max_success: number;
}

export const DEFAULT_REQUEST_LIMIT: RequestLimitConfig = { enabled: false, window_minutes: 1, max_requests: 0, max_success: 0 };

/** 与后端 model 常量同一套范围（改了要一起改）。 */
export const REQUEST_LIMIT_MIN_WINDOW_MINUTES = 1;
export const REQUEST_LIMIT_MAX_WINDOW_MINUTES = 1440;
export const REQUEST_LIMIT_MAX_COUNT = 100000000;

/** 解析 settings 里的 JSON：空串/坏 JSON 一律回到出厂值（老库升级后也是这样）。 */
export function parseRequestLimitConfig(raw: string | undefined): RequestLimitConfig {
    const trimmed = (raw ?? '').trim();
    if (!trimmed) return { ...DEFAULT_REQUEST_LIMIT };
    try {
        const parsed = JSON.parse(trimmed) as Partial<RequestLimitConfig>;
        return {
            enabled: parsed.enabled === true,
            window_minutes: Number(parsed.window_minutes) || 0,
            max_requests: Number(parsed.max_requests) || 0,
            max_success: Number(parsed.max_success) || 0,
        };
    } catch {
        return { ...DEFAULT_REQUEST_LIMIT };
    }
}

export function serializeRequestLimitConfig(cfg: RequestLimitConfig): string {
    return JSON.stringify({
        enabled: cfg.enabled,
        window_minutes: cfg.window_minutes,
        max_requests: cfg.max_requests,
        max_success: cfg.max_success,
    });
}

/** 每一项的合法范围检查（返回错的字段名，null = 全合法）。 */
export function requestLimitDraftError(draft: { windowMinutes: string; maxRequests: string; maxSuccess: string }): 'badWindow' | 'badRequests' | 'badSuccess' | null {
    const digits = (v: string) => /^\d+$/.test(v.trim());
    if (!digits(draft.windowMinutes)) return 'badWindow';
    const window = Number(draft.windowMinutes);
    if (window < REQUEST_LIMIT_MIN_WINDOW_MINUTES || window > REQUEST_LIMIT_MAX_WINDOW_MINUTES) return 'badWindow';
    for (const key of ['maxRequests', 'maxSuccess'] as const) {
        if (!digits(draft[key])) return key === 'maxRequests' ? 'badRequests' : 'badSuccess';
        if (Number(draft[key]) > REQUEST_LIMIT_MAX_COUNT) return key === 'maxRequests' ? 'badRequests' : 'badSuccess';
    }
    return null;
}

type Draft = { enabled: boolean; windowMinutes: string; maxRequests: string; maxSuccess: string };

function draftFromConfig(cfg: RequestLimitConfig): Draft {
    return {
        enabled: cfg.enabled,
        windowMinutes: String(cfg.window_minutes || REQUEST_LIMIT_MIN_WINDOW_MINUTES),
        maxRequests: String(cfg.max_requests || 0),
        maxSuccess: String(cfg.max_success || 0),
    };
}

export function SettingRequestLimit() {
    const t = useTranslations('setting.requestLimit');
    const tSetting = useTranslations('setting');
    const { data: settings } = useSettingList();
    const setSetting = useSetSetting();

    const [draft, setDraft] = useState<Draft>(() => draftFromConfig(DEFAULT_REQUEST_LIMIT));
    // 最近一次从服务端读到的值：判断「没改」、失败回滚都看它。
    const [saved, setSaved] = useState<Draft>(() => draftFromConfig(DEFAULT_REQUEST_LIMIT));
    const lastSeen = useRef('');

    useEffect(() => {
        if (!settings) return;
        const raw = settings.find((s) => s.key === SettingKey.UserRequestLimit)?.value ?? '';
        if (raw === lastSeen.current) return;
        lastSeen.current = raw;
        const next = draftFromConfig(parseRequestLimitConfig(raw));
        queueMicrotask(() => {
            setDraft(next);
            setSaved(next);
        });
    }, [settings, lastSeen]);

    const error = requestLimitDraftError(draft);
    const dirty = JSON.stringify(draft) !== JSON.stringify(saved);

    const save = () => {
        if (error) {
            toast.error(t(error));
            return;
        }
        const cfg: RequestLimitConfig = {
            enabled: draft.enabled,
            window_minutes: Number(draft.windowMinutes),
            max_requests: Number(draft.maxRequests),
            max_success: Number(draft.maxSuccess),
        };
        setSetting.mutate(
            { key: SettingKey.UserRequestLimit, value: serializeRequestLimitConfig(cfg) },
            {
                onSuccess: () => {
                    setSaved(draft);
                    toast.success(tSetting('saved'));
                },
                onError: (mutateError) => toast.error(tSetting('saveFailed'), { description: (mutateError as { message?: string } | null)?.message }),
            },
        );
    };

    const field = (key: 'windowMinutes' | 'maxRequests' | 'maxSuccess', label: string, hint: string) => (
        <label className="grid min-w-0 gap-1">
            <span className="text-sm font-medium">{label}</span>
            <Input
                type="number"
                inputMode="numeric"
                min={key === 'windowMinutes' ? REQUEST_LIMIT_MIN_WINDOW_MINUTES : 0}
                max={key === 'windowMinutes' ? REQUEST_LIMIT_MAX_WINDOW_MINUTES : REQUEST_LIMIT_MAX_COUNT}
                step={1}
                value={draft[key]}
                onChange={(e) => setDraft((d) => ({ ...d, [key]: e.target.value.replace(/[^\d]/g, '') }))}
                aria-label={label}
                className={cn('rounded-xl', error === (key === 'windowMinutes' ? 'badWindow' : key === 'maxRequests' ? 'badRequests' : 'badSuccess') && 'border-destructive')}
            />
            <span className="text-xs text-muted-foreground">{hint}</span>
        </label>
    );

    return (
        <div data-setting-request-limit className="min-w-0 space-y-5 rounded-3xl border border-border bg-card p-4 sm:p-6">
            <div className="flex flex-wrap items-start justify-between gap-3">
                <div className="min-w-0">
                    <h2 className="flex min-w-0 items-center gap-2 text-lg font-bold text-card-foreground">
                        <Gauge className="h-5 w-5 shrink-0" />
                        {t('title')}
                    </h2>
                    <p className="mt-1 text-xs leading-5 text-muted-foreground">{t('description')}</p>
                </div>
                <label className="flex shrink-0 items-center gap-2">
                    <span className="text-sm">{t('enabled')}</span>
                    <Switch
                        checked={draft.enabled}
                        onCheckedChange={(enabled) => setDraft((d) => ({ ...d, enabled }))}
                        aria-label={t('enabled')}
                    />
                </label>
            </div>

            <div className="grid grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-4">
                {field('windowMinutes', t('windowMinutes'), t('windowMinutesHint'))}
                {field('maxRequests', t('maxRequests'), t('maxRequestsHint'))}
                {field('maxSuccess', t('maxSuccess'), t('maxSuccessHint'))}
            </div>

            <div className="flex flex-wrap items-center justify-between gap-3 border-t border-border/60 pt-4">
                <p className="text-xs leading-5 text-muted-foreground">{t('scopeHint')}</p>
                <Button type="button" onClick={save} disabled={!dirty || setSetting.isPending} className="rounded-xl">
                    {t('save')}
                </Button>
            </div>
        </div>
    );
}
