'use client';

import { useTranslations } from 'next-intl';
import { Switch } from '@/components/ui/switch';
import { cn } from '@/lib/utils';
import { Pill, input, label } from './ui-bits';

/**
 * 用户抽屉「限速」页：这个人自己的 RPM / TPM 限速（从 users-mutate-drawer.tsx 抽出来，
 * 那份文件只留抽屉骨架 + 表单，行数上限见 archguard / mobile-css-layer 用例）。
 *
 * 口径（用户 2026-12-10 原话）：界面上用 **RPM、TPM 和最大并发数** 说话，不再用「单用户例外」这种
 * 黑话，也不把输入置灰 —— 灰掉看起来像没生效。所以：
 *   - 顶栏是实底卡片（rounded-2xl border bg-card），不用 bg-muted/20、不加 opacity；
 *   - 状态用一枚明显的徽标说清楚：开着「已生效」（实心主色），关着「未开启（跟随默认）」；
 *   - RPM = 每分钟请求数（落库仍是 request_limit_requests，周期 >1 分钟时副标写明
 *     「当前按每 N 分钟计」，与后端同一句口径）；TPM = 每分钟 Token 数（固定 60 秒窗口）；
 *   - 三个输入都在主视图、手机上 44px 触控高度（ui-bits 的 input 自带 max-md:min-h-11）；
 *     最大并发数排在高级区之后单独一行（RPM / TPM 的输入下标是既有用例钉住的，不挪）；
 *   - 关着时往 RPM / TPM / 并发数里填一个正数就直接生效，周期空 / 0 一起补成 1 分钟；
 *   - 周期与「窗口内成功次数上限」收进 <details>：老用户原来就设过（周期 >1 分钟或
 *     成功次数 >0）时默认展开，旧值原样保留，不因为改版把它们藏起来。
 *
 * 这一层优先级最高，也不受全站总开关影响：开启后只按这里的 RPM / TPM / 并发数 / 成功次数限速（后端
 * resolveRequestLimit 的用户层先于方案与全站默认判定：全站「请求限制」开关关着、
 * 设置读不出来都一样生效），不再走方案和全站默认；渠道 RPM / TPM 限额照旧独立生效。0 = 不限；
 * 负数 / 非整数由抽屉保存前一并拒掉。
 */

export interface RateLimitDraft {
    requestLimitEnabled: boolean;
    requestLimitWindow: string;
    requestLimitRequests: string;
    requestLimitSuccess: string;
    requestLimitTPM: string;
    requestLimitMaxConcurrent: string;
}

type NumericField = 'requestLimitRequests' | 'requestLimitTPM' | 'requestLimitSuccess' | 'requestLimitMaxConcurrent';

/** 数字串 → 数字（空串 = 0；非法值照样交给抽屉的校验去标红，不在这里静默清零）。 */
function asNumber(value: string) {
    const trimmed = value.trim();
    return trimmed === '' ? 0 : Number(trimmed);
}

/** 周期空 / 0 时补 1 分钟：界面上「每分钟」就是默认口径（后端也按 1 分钟兜底）。 */
function withDefaultWindow(value: string) {
    return asNumber(value) >= 1 ? value : '1';
}

/** 最大并发数上限：与后端的 Validate 同一档（0 = 不限，故下限不拦；上限在输入框的 max 里落字）。 */
const RATE_LIMIT_MAX_CONCURRENT = 100000;

export function UserRateLimitSection({ draft, windowOk, rpmOk, tpmOk, successOk, maxConcurrentOk, onChange }: {
    draft: RateLimitDraft;
    windowOk: boolean;
    rpmOk: boolean;
    tpmOk: boolean;
    successOk: boolean;
    maxConcurrentOk: boolean;
    onChange: (patch: Partial<RateLimitDraft>) => void;
}) {
    const t = useTranslations('user.drawer');
    const digits = (value: string) => value.replace(/[^\d]/g, '');
    const windowMinutes = Math.max(1, asNumber(draft.requestLimitWindow) || 0);
    const enabled = draft.requestLimitEnabled;
    // 高级区默认展开条件：原来就按 N 分钟（>1）计，或者设过窗口成功次数 —— 旧值不许被藏起来。
    const advancedOpen = windowMinutes > 1 || asNumber(draft.requestLimitSuccess) > 0;

    // 关着时往 RPM / TPM / 并发数里填正数 = 明确要限速：直接生效，不必先回去点开关；周期顺手补齐。
    const onNumber = (field: NumericField, raw: string) => {
        const value = digits(raw);
        if (!enabled && field !== 'requestLimitSuccess' && asNumber(value) > 0) {
            onChange({ [field]: value, requestLimitEnabled: true, requestLimitWindow: withDefaultWindow(draft.requestLimitWindow) } as Partial<RateLimitDraft>);
            return;
        }
        onChange({ [field]: value } as Partial<RateLimitDraft>);
    };
    // 手动打开开关时同样把空周期补成 1 分钟；关掉时不动已填的周期（再打开还是原值）。
    const onToggle = (on: boolean) => onChange({ requestLimitEnabled: on, requestLimitWindow: on ? withDefaultWindow(draft.requestLimitWindow) : draft.requestLimitWindow });

    return (
        <section className="space-y-4">
            {/* 顶栏：实底卡片 + 状态徽标 + 开关。不置灰、不加 opacity —— 关着也清晰可读。 */}
            <div className="rounded-2xl border border-border bg-card px-4 py-3">
                <div className="flex items-start justify-between gap-3">
                    <div className="min-w-0">
                        <div className="text-sm font-medium">{t('rateLimitTitle')}</div>
                        <p className="mt-1 text-xs leading-5 text-muted-foreground">{t('rateLimitHint')}</p>
                    </div>
                    <div className="flex shrink-0 items-center gap-2">
                        <Pill tone={enabled ? 'pri' : 'outline'}>{enabled ? t('rateLimitOn') : t('rateLimitOff')}</Pill>
                        <Switch checked={enabled} aria-label={t('rateLimitTitle')} onCheckedChange={onToggle} />
                    </div>
                </div>
            </div>

            {/* 主输入：手机上 2 等列，44px 触控；边框常显（只有填错才变危险色）。 */}
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <label className="block min-w-0">
                    <div className={label}>{t('rateLimitRpm')}</div>
                    <input className={cn(input, !rpmOk && 'border-destructive')} type="number" min={0} step={1} inputMode="numeric"
                        placeholder={t('rateLimitZeroUnlimited')} value={draft.requestLimitRequests} aria-label={t('rateLimitRpm')}
                        onChange={(e) => onNumber('requestLimitRequests', e.target.value)} />
                    {windowMinutes > 1 && <p className="mt-1 text-[11px] leading-5 text-muted-foreground">{t('rateLimitRpmWindow', { minutes: windowMinutes })}</p>}
                </label>
                <label className="block min-w-0">
                    <div className={label}>{t('rateLimitTpm')}</div>
                    <input className={cn(input, !tpmOk && 'border-destructive')} type="number" min={0} step={1} inputMode="numeric"
                        placeholder={t('rateLimitZeroUnlimited')} value={draft.requestLimitTPM} aria-label={t('rateLimitTpm')}
                        onChange={(e) => onNumber('requestLimitTPM', e.target.value)} />
                    <p className="mt-1 text-[11px] leading-5 text-muted-foreground">{t('rateLimitTpmWindow')}</p>
                </label>
            </div>

            {/* 高级：周期 + 窗口内成功次数上限。老配置默认展开，旧值一眼可见。 */}
            <details open={advancedOpen} className="rounded-2xl border border-border bg-card px-4 py-3">
                <summary className="cursor-pointer text-sm font-medium">{t('rateLimitAdvanced')}</summary>
                <div className="mt-3 grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <label className="block min-w-0">
                        <div className={label}>{t('rateLimitWindow')}</div>
                        <input className={cn(input, !windowOk && 'border-destructive')} type="number" min={1} max={1440} step={1} inputMode="numeric"
                            placeholder="1" value={draft.requestLimitWindow} aria-label={t('rateLimitWindow')}
                            onChange={(e) => onChange({ requestLimitWindow: digits(e.target.value) })} />
                    </label>
                    <label className="block min-w-0">
                        <div className={label}>{t('rateLimitSuccess')}</div>
                        <input className={cn(input, !successOk && 'border-destructive')} type="number" min={0} step={1} inputMode="numeric"
                            placeholder={t('rateLimitZeroUnlimited')} value={draft.requestLimitSuccess} aria-label={t('rateLimitSuccess')}
                            onChange={(e) => onNumber('requestLimitSuccess', e.target.value)} />
                    </label>
                </div>
                <p className="mt-2 text-[11px] leading-5 text-muted-foreground">{t('rateLimitFootnote')}</p>
            </details>

            {/* 最大并发数：主视图常显，跟在高级区后面单独一行（手机上整行、桌面半宽）。 */}
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <label className="block min-w-0">
                    <div className={label}>{t('rateLimitMaxConcurrent')}</div>
                    <input className={cn(input, 'max-md:min-h-11', !maxConcurrentOk && 'border-destructive')} type="number" min={0} max={RATE_LIMIT_MAX_CONCURRENT} step={1} inputMode="numeric"
                        placeholder={t('rateLimitZeroUnlimited')} value={draft.requestLimitMaxConcurrent ?? ''} aria-label={t('rateLimitMaxConcurrent')}
                        onChange={(e) => onNumber('requestLimitMaxConcurrent', e.target.value)} />
                    <p className="mt-1 text-[11px] leading-5 text-muted-foreground">{t('rateLimitMaxConcurrentHint')}</p>
                </label>
            </div>
        </section>
    );
}
