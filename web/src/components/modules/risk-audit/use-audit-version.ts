import { useEffect, useState } from 'react';

import type { Setting } from '@/api/endpoints/setting';

// The mutation queue hands off synchronously. Do not take a fresh version from
// a background refresh while the user is still looking at an older draft.
export function createAuditVersion(audit: string | undefined, base: string | undefined) {
    return {
        get audit() { return audit; },
        get base() { return base; },
        sync(next: string | undefined, nextBase: string | undefined) {
            audit = next;
            base = nextBase;
        },
        accept(saved?: Setting) { if (saved?.revision) audit = saved.revision; },
        acceptBase(saved?: Setting) { if (saved?.revision) base = saved.revision; },
    };
}

export function useAuditVersion(audit: string | undefined, base: string | undefined, refetch?: () => unknown) {
    const [state] = useState(() => createAuditVersion(audit, base));
    useEffect(() => {
        if (typeof window === 'undefined') return;
        const update = () => { void refetch?.(); };
        window.addEventListener('moxia:audit-saved', update);
        return () => window.removeEventListener('moxia:audit-saved', update);
    }, [refetch]);
    return {
        get audit() { return state.audit; },
        get base() { return state.base; },
        sync: state.sync,
        accept: state.accept,
        acceptBase: state.acceptBase,
        onFailure(error: unknown) {
            const code = (error as { code?: number } | null)?.code;
            if (code !== 409 && code !== 428) return false;
            void refetch?.();
            return true;
        },
    };
}
