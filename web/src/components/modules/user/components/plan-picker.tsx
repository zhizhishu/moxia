'use client';

import { Check } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SELECT_ALL_SENTINEL, fromSelectValue, toSelectValue } from '@/components/ui/select';
import { cn } from '@/lib/utils';
import { planLabel } from './shared';
import { HelpTip } from './ui-bits';

// 空态（站点一档都没建）与「编辑态仍要显示主档行」共用同一份样式。
const emptyClass = 'rounded-xl border border-dashed border-border px-3 py-4 text-center text-xs text-muted-foreground';

// 能用的方案（点选）+ 用哪个当主档。主档必须在「已勾选且启用」的里面。
// 「至少选一个」不在选的当下即时标红（边选边报红太噪），两个弹窗都在点「保存」时拦一次。
//
// explicitMaster 只给「编辑已有用户」开：主档与列表同一口径（正数 ID 就是主档，0 才是待确认），
// 取消当前主档就回「待确认」，绝不拿首项顶上；可选集合只收「已勾选且启用」。
// 新建用户 / 改 Key / 批量改方案都不开这个模式，渲染与提交与以前逐字等价（预选首项、文案「默认」）。
export function PlanPicker({ plans, value, defaultID, onChange, explicitMaster = false }: {
    plans: AccessPlan[];
    value: number[];
    defaultID?: number;
    onChange: (ids: number[], defaultID: number | undefined) => void;
    explicitMaster?: boolean;
}) {
    const t = useTranslations('user.plans');
    const ut = useTranslations('user');
    // 与表格 userMasterPlanID 同口径：正数 ID = 主档（哪怕方案已停用也只显示、不再给选），0 = 待确认。
    const master = Number(defaultID) || 0;
    const pendingMaster = explicitMaster && master <= 0;
    const masterChoices = explicitMaster ? plans.filter((p) => value.includes(p.id) && p.enabled) : plans.filter((p) => value.includes(p.id));
    const masterNotSelectable = explicitMaster && master > 0 && !masterChoices.some((p) => p.id === master);
    const currentMaster = master > 0 ? plans.find((p) => p.id === master) : undefined;
    const toggle = (id: number) => {
        const next = value.includes(id) ? value.filter((x) => x !== id) : [...value, id];
        if (next.includes(master)) { onChange(next, master); return; }
        onChange(next, explicitMaster ? undefined : next[0]);
    };
    const effectiveDefault = explicitMaster
        ? (master > 0 ? master : undefined)
        : (defaultID && value.includes(defaultID) ? defaultID : value[0]);
    // 站点一档都没建：沿用空态文案；但编辑用户不能就此跳过主档行（他可能是「待确认」）。
    if (plans.length === 0 && !explicitMaster) return <div className={emptyClass}>{t('none')}</div>;
    return (
        <div>
            {plans.length === 0 ? <div className={emptyClass}>{t('none')}</div> : (
                <div className="flex flex-wrap gap-2">
                    {plans.map((p) => {
                        const on = value.includes(p.id);
                        return (
                            <button
                                key={p.id}
                                type="button"
                                aria-pressed={on}
                                title={p.slug}
                                onClick={() => toggle(p.id)}
                                className={cn(
                                    'inline-flex max-w-[11rem] items-center justify-center gap-1 rounded-full border px-4 py-1 text-xs font-medium max-md:min-h-11',
                                    on ? 'border-transparent bg-primary text-primary-foreground' : 'border-border text-muted-foreground hover:text-foreground'
                                )}
                            >
                                {on && <Check className="size-3 shrink-0" />}
                                <span className="truncate">{planLabel(p)}</span>
                            </button>
                        );
                    })}
                </div>
            )}
            {/* 编辑态未指派（一个方案都没勾）也要看到「待确认」，所以这里不能只看 value.length。 */}
            {(value.length > 0 || explicitMaster) && (
                <div className="mt-3 grid grid-cols-[auto_1fr] items-center gap-3">
                    {/* 标题两支：编辑态换成「设置主档」+ 主档说明（与表格同源 table.masterTip）；其余场景保持原样。 */}
                    {explicitMaster ? (
                        <div className="flex items-center gap-1 text-xs text-muted-foreground">
                            {t('setMaster')}
                            <HelpTip content={ut('table.masterTip')} />
                        </div>
                    ) : (
                        <div className="text-xs text-muted-foreground">{t('default')}</div>
                    )}
                    <div className="min-w-0">
                        <Select
                            value={toSelectValue(effectiveDefault == null ? '' : String(effectiveDefault))}
                            onValueChange={(next) => onChange(value, Number(fromSelectValue(next)) || undefined)}
                        >
                            <SelectTrigger aria-label={explicitMaster ? t('setMaster') : t('default')} className={cn('w-full', pendingMaster && 'text-muted-foreground')}>
                                <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                                {/* 编辑态始终给「待确认」项：选它 = 取消主档（不自动补选），已有主档时也能直接清掉。 */}
                                {explicitMaster && <SelectItem value={SELECT_ALL_SENTINEL}>{ut('table.masterPending')}</SelectItem>}
                                {/* 当前主档已停用/不在勾选里：照列表口径显示（正数 ID 就是主档），标成不可再选，不谎报待确认。 */}
                                {masterNotSelectable && <SelectItem value={String(master)} disabled>{`${currentMaster ? planLabel(currentMaster) : `#${master}`} · ${ut('table.master')}`}</SelectItem>}
                                {masterChoices.map((p) => (
                                    <SelectItem key={p.id} value={String(p.id)}>{planLabel(p)}{explicitMaster && p.id === master ? ` · ${ut('table.master')}` : ''}</SelectItem>
                                ))}
                            </SelectContent>
                        </Select>
                    </div>
                </div>
            )}
        </div>
    );
}
