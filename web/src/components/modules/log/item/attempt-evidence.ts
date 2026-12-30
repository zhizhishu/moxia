import type { ChannelAttempt, RelayLog } from '@/api/endpoints/log';

// The order is a receipt order, not necessarily a timeline. Only new rows
// carry explicit dispatch metadata. A legacy raced_out message is definitive.
type Attempt = ChannelAttempt & { dispatch_mode?: 'serial' | 'race' };
export function attemptKind(a: Attempt): 'raceLost' | 'racing' | 'serial' | undefined {
    if (a.status === 'failed' && a.msg === 'raced_out') return 'raceLost';
    if (a.status !== 'success' && a.status !== 'failed') return;
    if (a.dispatch_mode === 'race') return 'racing';
    if (a.dispatch_mode === 'serial') return 'serial';
}

export function attemptHTTP(a: Attempt): string {
    const status = a.http_status;
    return status && Number.isInteger(status) && status >= 100 && status <= 599 ? `HTTP ${status}` : '';
}

export function cancellationKind(log: Pick<RelayLog, 'error_code'>) {
    switch (log.error_code) {
        case 'moxia_request_canceled': case 'octopus_request_canceled': return 'operatorCanceled';
        case 'moxia_client_canceled': case 'octopus_client_canceled': return 'clientCanceled';
        default: return undefined;
    }
}
