'use client';

import { useEffect, useMemo, useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import { toast } from '@/components/common/Toast';
import type { Channel } from '@/api/endpoints/channel';
import { useAuditBudget, useClearUnpinnedCreatives, useCreativeRound, useCreativeRounds, useDeleteCreative,
    usePinCreative, useCreativeControl, useCreativeProgress, type CreativeItem, type CreativeCommand,
    type CreativeProgress } from '@/api/endpoints/model-audit';
import { CreativeRoundComposer } from './CreativeRoundComposer';
import { CreativeRoundToolbar, CreativeConfirm } from './CreativeRoundToolbar';
import { CreativeCard } from './CreativeCard';
import { CreativeDialogs } from './CreativeDialogs';
import { useCreativeClock, useCreativeForeground } from './use-creative-clock';
import { useCreativeArtifacts } from './use-creative-artifacts';
import { active, artifactKey, controlReady, generationOf, mayRound, mergeRound, retryable, terminal, terminalStamp } from './creative-control-model';

function snapshot(p: CreativeProgress, c: CreativeCommand) {
    return c.id !== undefined ? p.items.filter(i=>i.id===c.id).map(i=>artifactKey(i)+':'+i.status).join('')
        : String(p.revision) + ':' + p.items.filter(i=>retryable(i.status)).map(artifactKey).sort().join(',');
}

export function PelicanTest({ channels }: { channels: Channel[] }) {
    const t = useTranslations('modelAudit.pelican');
    const front = useCreativeForeground();
    const [roundId, setRoundId] = useState('');
    const [zoom, setZoom] = useState<string | null>(null);
    const [source, setSource] = useState<string | null>(null);
    const [confirm, setConfirm] = useState<{cmd?: CreativeCommand; stamp: string; message: string; round: string} | null>(null);
    const trigger = useRef<HTMLElement | null>(null);
    const lock = useRef(false);
    const [checking, setChecking] = useState(false);
    const [receipt, setReceipt] = useState<{round: string; message: string} | null>(null);
    const rounds = useCreativeRounds(30);
    const budget = useAuditBudget();
    const selected = roundId || rounds.data?.[0]?.round_id || '';
    const current = useRef(selected);
    current.current = selected;
    const progress = useCreativeProgress(selected, front);
    const view = progress.data;
    const p = controlReady(view) ? view : undefined;
    const stamp = terminalStamp(view);
    const detail = useCreativeRound(selected, front && !!stamp);
    const requested = useRef('');
    const refetchDetail = detail.refetch;
    useEffect(() => {
        if (!front || !stamp || !detail.data || detail.isError || detail.isFetching || !view || Array.isArray(view)) return;
        const key = selected + '|' + stamp;
        const full = new Set(detail.data.map(i => artifactKey(i) + ':' + i.status));
        const missing = view.items.some(i=>terminal(i.status) && !full.has(artifactKey(i) + ':' + i.status));
        if (missing && requested.current !== key) {
            requested.current = key;
            void refetchDetail({cancelRefetch:false});
        }
    }, [selected, stamp, front, refetchDetail, detail.data, detail.isError, detail.isFetching, view]);
    const items = useMemo(() => mergeRound(view, detail.data), [view, detail.data]);
    const refreshArtifact = Array.isArray(view) ? progress.refetch : refetchDetail;
    const downloadPNG = useCreativeArtifacts(items, selected, refreshArtifact, !!p && front && !progress.isError);
    const now = useCreativeClock(p, front, progress.dataUpdatedAt);
    const pin = usePinCreative();
    const remove = useDeleteCreative();
    const clear = useClearUnpinnedCreatives();
    const control = useCreativeControl();
    const failed = rounds.isError || progress.isError || (!!stamp && detail.isError);
    const enabled = !!p && !failed && front;
    const remaining = budget.isError ? undefined : budget.data?.remaining;
    const busy = checking || control.isPending || pin.isPending || remove.isPending || clear.isPending;
    const unknown = () => toast.error(t('commandUnknown'));
    const read = () => {
        if (!front) return;
        void rounds.refetch();
        if (selected) void progress.refetch({cancelRefetch:false});
        if (stamp && detail.isError) void refetchDetail({cancelRefetch:false});
        if (budget.isError) void budget.refetch();
    };
    const isOffline = () => globalThis.navigator?.onLine === false;
    const run = async (cmd: CreativeCommand, expected: string, check: boolean) => {
        if (lock.current || !enabled || !p || isOffline() || cmd.round !== selected) return;
        lock.current = true;
        setChecking(true);
        try {
            const result = check ? await progress.refetch({cancelRefetch:false}) : progress;
            const v = result.data;
            if (result.isError || !controlReady(v) || current.current !== cmd.round || isOffline() ||
                snapshot(v,cmd) !== expected || (cmd.id === undefined && !mayRound(v,cmd.action,remaining))) {
                toast.warning(t('changed')); return;
            }
            if (cmd.id !== undefined) {
                const i=v.items.find(i=>i.id===cmd.id);
                if (!i || generationOf(i)!==cmd.generation || (cmd.action==='retry'
                    ? !(retryable(i.status) || i.status==='canceled') || v.mode==='paused' || (remaining??0)<1
                    : !active(i.status) || i.stop_requested)) { toast.warning(t('changed')); return; }
            }
            const res = await control.mutateAsync(cmd);
            setReceipt({round:cmd.round, message:t('receipt', {count:res.changed ?? 0, settling:res.settling_running ?? 0})});
        } catch { unknown(); } finally { lock.current = false; setChecking(false); }
    };
    const issue = (cmd: CreativeCommand) => {
        if (!p || !enabled || busy) return;
        const mark = snapshot(p,cmd);
        if (cmd.action === 'pause' || cmd.action === 'resume' || (cmd.action === 'cancel' && cmd.id !== undefined)) {
            void run(cmd,mark,false); return;
        }
        const targets = p.items.filter(i=>cmd.id === undefined ? retryable(i.status) : i.id === cmd.id);
        const n = targets.length;
        const bounded = targets.every(i=>Number.isSafeInteger(i.max_retries) && Number(i.max_retries)>=0);
        const upper = targets.reduce((v,i)=>v + 1 + Number(i.max_retries ?? 0),0);
        trigger.current = typeof document === 'undefined' ? null : document.activeElement as HTMLElement | null;
        const message = cmd.action === 'cancel' ? t('stopConfirm') : t('retryConfirm', {count:n}) + (bounded ? ' ' + t('retryBound',{upper}) : '');
        setConfirm({cmd,stamp:mark,message,round:selected});
    };
    const clearPrompt = () => {
        trigger.current = typeof document === 'undefined' ? null : document.activeElement as HTMLElement | null;
        setConfirm({stamp:'',message:t('clearConfirm'),round:selected});
    };
    const accept = () => {
        const saved=confirm; setConfirm(null);
        if (!saved || saved.round !== selected || busy || !enabled) return;
        if (saved.cmd) {void run(saved.cmd,saved.stamp,true); return;}
        clear.mutate(undefined,{onError:unknown,onSuccess:()=>setRoundId('')});
    };
    const select = (id: string) => {setRoundId(id);setConfirm(null);setZoom(null);setSource(null);if (id !== selected) void rounds.refetch();};
    const deleteItem = (item: CreativeItem) => {
        if (enabled && terminal(item.status)) remove.mutate(item.id, {
            onError:unknown, onSuccess:()=>{if (items.length===1) setRoundId('');},
        });
    };
    return <div className="min-w-0 space-y-4 max-sm:[&_button]:min-h-11">
        <CreativeRoundComposer channels={channels} budget={budget.isError ? undefined : budget.data} capable={!!p || (rounds.isSuccess && !rounds.data?.length)}
            hasHistory={!!rounds.data?.length} online={front} onCreated={select} />
        <CreativeRoundToolbar rounds={rounds.data ?? []} roundId={selected} select={select} progress={p}
            enabled={enabled} remaining={remaining} issue={issue} read={read} clear={clearPrompt} busy={busy}
            sync={progress.dataUpdatedAt} failure={failed} />
        {receipt?.round === selected && <p role="status">{receipt.message}</p>}
        {!selected && !failed && <p className="px-1 text-sm leading-6 text-muted-foreground">{t('noArt')} · {t('firstRound')}</p>}
        {selected && !view && !failed && <p>{t('loading')}</p>}
        {view && !items.length && !failed && <p>{t('emptyRound')}</p>}
        <div className="grid grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:lg:col-span-4">
            {items.map(i=><CreativeCard key={artifactKey(i)} item={i} busy={busy} now={now}
                control={{enabled, remaining, mode:p?.mode, issue, busy}}
                onZoom={()=>setZoom(artifactKey(i))} onSource={()=>setSource(artifactKey(i))}
                onPin={()=>{if(enabled && terminal(i.status)) pin.mutate({id:i.id,pinned:!i.pinned},{onError:unknown});}}
                onDelete={()=>deleteItem(i)} onDownloadPNG={()=>void downloadPNG(i)} />)}
        </div>
        <CreativeDialogs zoom={items.find(i=>artifactKey(i)===zoom)} source={items.find(i=>artifactKey(i)===source)}
            setZoom={setZoom} setSource={setSource} downloadPNG={downloadPNG} />
        {confirm?.round === selected && <CreativeConfirm message={confirm.message} trigger={trigger.current}
            close={()=>setConfirm(null)} accept={accept} />}
    </div>;
}
