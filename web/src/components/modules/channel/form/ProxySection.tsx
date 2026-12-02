import { useState } from 'react';
import { useTestChannelProxy, type ProxyTestResult } from '@/api/endpoints/channel';
import { Loader2, Timer } from 'lucide-react';
import { Switch } from '@/components/ui/switch';
import { Input } from '@/components/ui/input';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import type { FormContext } from './types';

export function useProxySection({ formData, onFormDataChange, t, idPrefix }: FormContext) {
    const [proxyTestResult, setProxyTestResult] = useState<ProxyTestResult | null>(null);
    const testChannelProxy = useTestChannelProxy();
    const handleTestProxy = () => {
        const proxyVal = formData.channel_proxy?.trim();
        if (!proxyVal) return;
        setProxyTestResult(null);
        testChannelProxy.mutate(
            { channel_proxy: proxyVal, base_url: formData.base_urls?.[0]?.url?.trim() || '' },
            {
                onSuccess: (data) => setProxyTestResult(data),
                onError: (error) => setProxyTestResult({ ok: false, delay_ms: 0, message: error.message }),
            }
        );
    };
    return (
        <>
            <div className="space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                    <label htmlFor={`${idPrefix}-channel-proxy`} className="text-sm font-medium text-card-foreground">{t('channelProxy')}</label>
                    <label className="flex min-w-0 items-center gap-2 cursor-pointer">
                        <Switch checked={formData.proxy} onCheckedChange={(checked) => onFormDataChange({ ...formData, proxy: checked })} />
                        <span className="min-w-0 text-sm text-card-foreground">{t('proxy')}</span>
                    </label>
                </div>
                <div className="flex items-center gap-2">
                    <Input
                        id={`${idPrefix}-channel-proxy`}
                        type="text"
                        value={formData.channel_proxy}
                        onChange={(e) => {
                            onFormDataChange({ ...formData, channel_proxy: e.target.value });
                            setProxyTestResult(null);
                        }}
                        placeholder={t('channelProxyPlaceholder')}
                        disabled={!formData.proxy}
                        className="flex-1 rounded-xl disabled:cursor-not-allowed disabled:opacity-50"
                    />
                    <Button
                        type="button" variant="ghost" size="sm" onClick={handleTestProxy}
                        disabled={!formData.proxy || !formData.channel_proxy?.trim() || testChannelProxy.isPending}
                        title={!formData.channel_proxy?.trim() ? t('proxyTestDisabled') : t('proxyTest')}
                        className="h-9 shrink-0 px-2.5 rounded-xl text-muted-foreground hover:text-foreground disabled:opacity-40 hover:bg-transparent"
                    >
                        {testChannelProxy.isPending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Timer className="h-3.5 w-3.5" />}
                        <span className="ml-1.5 text-xs">{t('proxyTest')}</span>
                    </Button>
                </div>
                {proxyTestResult && (
                    <p className={cn('text-xs', proxyTestResult.ok ? 'text-emerald-600 dark:text-emerald-400' : 'text-destructive')}>
                        {proxyTestResult.ok ? `✓ ${proxyTestResult.delay_ms}ms` : `✗ ${proxyTestResult.message}`}
                    </p>
                )}
            </div>
        </>
    );
}
