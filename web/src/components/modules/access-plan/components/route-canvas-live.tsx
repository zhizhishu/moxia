'use client';

import { useEffect, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { useRoutingStream } from '@/api/endpoints/routing';
import { canvasActivity, type CanvasActivity } from '../canvas-activity';
import { accessPlanText as t } from '../text';

type Props = {
    planID: number;
    onActivity: (next: CanvasActivity) => void;
    busy?: boolean;
    draft?: boolean;
    failed?: boolean;
    configError?: boolean;
    disabled?: boolean;
};

// Keep the stream subscription outside the graph layout. A progress event
// must not refit the viewport or replace a dirty editor's draft.
export function RouteCanvasLive({ planID, onActivity, busy, draft, failed, configError, disabled }: Props) {
    const client = useQueryClient();
    const [visible, setVisible] = useState(true);
    useEffect(() => {
        const check = () => setVisible(!document.hidden);
        check();
        document.addEventListener('visibilitychange', check);
        return () => document.removeEventListener('visibilitychange', check);
    }, []);
    const { routes, isConnected, isLoading, serverTimeSkewMs } = useRoutingStream({
        enabled: visible && planID > 0,
        canvasPlanID: planID,
        onCanvasChange: () => {
            void client.invalidateQueries({ queryKey: ['access-plans', 'list'] });
            void client.invalidateQueries({ queryKey: ['channels', 'list'] });
        },
    });
    const state = busy ? 'saving' : failed ? 'failed' : draft ? 'draft' : configError ? 'stale'
        : disabled ? 'disabled' : !visible || !isConnected ? (isLoading && visible ? 'connecting' : 'offline') : 'connected';
    useEffect(() => {
        onActivity(state === 'connected' ? canvasActivity(routes, planID, Date.now() + serverTimeSkewMs) : new Map());
    }, [routes, planID, serverTimeSkewMs, state, onActivity]);
    return <span role="status" data-canvas-state={state} className={state === 'connected'
        ? 'inline-flex items-center gap-1 text-xs font-medium text-primary'
        : 'inline-flex items-center gap-1 text-xs font-medium text-muted-foreground'}>
        <span aria-hidden="true" className="size-1.5 shrink-0 rounded-full bg-current" />
        {t('routes.live.' + state)}
    </span>;
}
