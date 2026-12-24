'use client';

import { useState, type ReactNode } from 'react';
import { Loader2 } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { toast } from '@/components/common/Toast';
import { useAdjustUserBalance, useUserBalanceLog, type User } from '@/api/endpoints/user';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { cn } from '@/lib/utils';
import { computeBalancePreview, formatUSD, type BalanceMode } from '../lib/balance-preview';
import { nowUnix } from '../lib/format';
import { useRelTime } from './shared';
import { HelpTip, Seg, btn, btnPrimary, chip, input, label } from './ui-bits';

const QUICK = [5, 10, 50, 100];

// 调整余额：加 / 减 / 直接改成 + 金额 + 一行预览 + 原因（记进余额记录）。
// 加和减在后端是一条 balance = balance ± ? 的 UPDATE，不会盖掉同时进行的扣费。
export function UserQuotaDialog({ user, open, onOpenChange }: { user: User | null; open: boolean; onOpenChange: (open: boolean) => void }) {
    const t = useTranslations('user.balanceDialog');
    const adjust = useAdjustUserBalance();
    const [mode, setMode] = useState<BalanceMode>('add');
    const [amount, setAmount] = useState('');
    const [reason, setReason] = useState('');
    const current = user?.balance ?? 0;
    const preview = computeBalancePreview(current, mode, amount);

    const close = (next: boolean) => {
        if (!next) { setAmount(''); setReason(''); setMode('add'); }
        onOpenChange(next);
    };

    const submit = () => {
        if (!user || !preview.ok) return;
        adjust.mutate({ id: user.id, mode, amount: preview.amount, reason: reason.trim() || undefined }, {
            onSuccess: (res) => {
                toast.success(t('done', { balance: formatUSD(res.user.balance) }));
                close(false);
            },
            onError: (error) => toast.error(t('failed'), { description: (error as { message?: string } | null)?.message }),
        });
    };

    const sign = mode === 'add' ? '+' : '-';
    let previewLine: ReactNode;
    if (preview.error === 'not_enough') previewLine = <span className="text-destructive">{t('notEnough', { current: formatUSD(current) })}</span>;
    else if (preview.error === 'invalid' || preview.error === 'not_positive' || preview.error === 'negative') previewLine = <span className="text-destructive">{t('invalid')}</span>;
    else if (!preview.ok) previewLine = <span className="text-muted-foreground">{t('enterAmount')}</span>;
    else if (mode === 'set') previewLine = <><span className="text-muted-foreground">{t('after')}</span> <span className="tabular-nums">{formatUSD(current)} →</span> <b className="font-semibold tabular-nums">{formatUSD(preview.next)}</b></>;
    else previewLine = <><span className="text-muted-foreground">{t('after')}</span> <span className="tabular-nums">{formatUSD(current)} {sign} {formatUSD(preview.amount)} =</span> <b className="font-semibold tabular-nums">{formatUSD(preview.next)}</b></>;

    return (
        <Dialog open={open} onOpenChange={close}>
            <DialogContent className="sm:max-w-[440px]">
                <DialogHeader>
                    <DialogTitle>{t('title')}</DialogTitle>
                    <DialogDescription>{t('subtitle', { name: user?.username ?? '', balance: formatUSD(current) })}</DialogDescription>
                </DialogHeader>
                <div className="space-y-4">
                    <div>
                        <div className={label}>{t('how')}<HelpTip content={t('howTip')} /></div>
                        <Seg
                            glide
                            value={mode}
                            onChange={setMode}
                            className="w-full"
                            itemClassName="flex-1"
                            options={[
                                { value: 'add', label: t('add') },
                                { value: 'subtract', label: t('subtract') },
                                { value: 'set', label: t('set') },
                            ]}
                        />
                    </div>
                    <div>
                        <div className={label}>{t('amount')}</div>
                        <input
                            autoFocus
                            inputMode="decimal"
                            value={amount}
                            onChange={(e) => setAmount(e.target.value)}
                            onKeyDown={(e) => { if (e.key === 'Enter') submit(); }}
                            placeholder="0.00"
                            className={input}
                        />
                        {mode !== 'set' && (
                            <div className="mt-2 flex gap-2">
                                {QUICK.map((n) => (
                                    <button key={n} type="button" className={chip} onClick={() => setAmount(String(n))}>{sign}{n}</button>
                                ))}
                            </div>
                        )}
                    </div>
                    <div data-balance-preview className={cn('rounded-xl bg-muted/50 px-3 py-3 text-sm')}>{previewLine}</div>
                    <div>
                        <div className={label}>{t('reason')}<HelpTip content={t('reasonTip')} /></div>
                        <input
                            value={reason}
                            maxLength={255}
                            onChange={(e) => setReason(e.target.value)}
                            placeholder={t('reasonPlaceholder')}
                            className={input}
                        />
                    </div>
                </div>
                <DialogFooter>
                    <button type="button" className={btn} onClick={() => close(false)}>{t('cancel')}</button>
                    <button type="button" className={btnPrimary} disabled={!preview.ok || adjust.isPending} onClick={submit}>
                        {adjust.isPending && <Loader2 className="size-4 animate-spin" />}
                        {t('confirm')}
                    </button>
                </DialogFooter>
            </DialogContent>
        </Dialog>
    );
}

const LEDGER_FILTERS = ['all', 'charge', 'refund', 'add', 'subtract', 'set'] as const;
type LedgerFilter = typeof LEDGER_FILTERS[number];
const isLedgerMode = (mode: string): mode is Exclude<LedgerFilter, 'all'> =>
    mode !== 'all' && LEDGER_FILTERS.some((item) => item === mode);

const ledgerUSD = new Intl.NumberFormat('en-US', {
    style: 'currency', currency: 'USD', minimumFractionDigits: 2, maximumFractionDigits: 6, signDisplay: 'exceptZero',
});

const RECENT_LIMIT = 50;
const PAGE_SIZE = 5;

// The API returns the newest records for this user. Filter the whole loaded window before slicing for display.
export function UserBalanceHistory({ userId }: { userId: number }) {
    const t = useTranslations('user.drawer.ledger');
    const rel = useRelTime();
    const [filter, setFilter] = useState<LedgerFilter>('all');
    const [visible, setVisible] = useState(PAGE_SIZE);
    const { data: rows, isError } = useUserBalanceLog(userId, RECENT_LIMIT);
    if (isError || !rows) {
        return <p role="status" className="mt-4 text-xs text-muted-foreground">{t(isError ? 'unavailable' : 'loading')}</p>;
    }
    if (!rows.length) return <p className="mt-4 text-xs text-muted-foreground">{t('empty')}</p>;
    const matches = filter === 'all' ? rows : rows.filter((row) => row.mode === filter);
    const now = nowUnix();
    return (
        <div className="mt-4 min-w-0 space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
                <h5 className="text-xs font-medium">{t('recent', { n: rows.length })}</h5>
                <Select value={filter} onValueChange={(value) => {
                    if (value === 'all' || isLedgerMode(value)) { setFilter(value); setVisible(PAGE_SIZE); }
                }}>
                    <SelectTrigger size="sm" aria-label={t('filter')} className="max-md:min-h-11"><SelectValue /></SelectTrigger>
                    <SelectContent align="end">{LEDGER_FILTERS.map((key) => (
                        <SelectItem key={key} value={key} className="max-md:min-h-11">{t(key)}</SelectItem>
                    ))}</SelectContent>
                </Select>
            </div>
            {!matches.length && <p role="status" className="text-xs text-muted-foreground">{t('noMatch')}</p>}
            <ul data-balance-history className="min-w-0 space-y-4 text-xs">
                {matches.slice(0, visible).map((row) => {
                    const delta = Number.isFinite(row.delta) ? ledgerUSD.format(row.delta) : '—';
                    const actor = row.mode !== 'charge' && row.mode !== 'refund' ? row.actor_name : '';
                    return (
                        <li key={row.id} className="min-w-0 space-y-1">
                            <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-2">
                                <span className="min-w-0 wrap-anywhere font-medium">{isLedgerMode(row.mode)
                                    ? t(row.mode) : row.mode ? t('unknownMode', { mode: row.mode }) : t('unknown')}</span>
                                <bdi className={cn('font-medium tabular-nums', delta.startsWith('-') ? 'text-destructive' : delta.startsWith('+') && 'text-primary')}>{delta}</bdi>
                            </div>
                            <p className="min-w-0 wrap-anywhere text-muted-foreground">{actor ? `${actor} · ` : ''}{rel(row.created_at, now)}</p>
                            {row.reason && <p className="min-w-0 wrap-anywhere text-muted-foreground">{row.reason}</p>}
                            {row.task_id && <p className="min-w-0 wrap-anywhere">{t('task')}: <bdi dir="ltr" className="font-mono">{row.task_id}</bdi></p>}
                            {row.receipt_id && <p className="min-w-0 wrap-anywhere">{t('receipt')}: <bdi dir="ltr" className="font-mono">{row.receipt_id}</bdi></p>}
                        </li>
                    );
                })}
            </ul>
            {matches.length > visible && <button type="button" className={cn(btn, 'max-md:min-h-11')} onClick={() => setVisible((n) => n + PAGE_SIZE)}>{t('more')}</button>}
        </div>
    );
}
