import { Globe } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { Channel } from '@/api/endpoints/channel';
import { MonoSafeText } from '@/components/common/SafeText';
import { Badge } from '@/components/ui/badge';
import { cn } from '@/lib/utils';

export function ChannelDetailBaseUrls({ baseUrls }: { baseUrls: Channel['base_urls'] }) {
    const t = useTranslations('channel.detail');
    return (
        <section className="space-y-3">
            <h4 className="flex items-center gap-2 text-xs font-semibold text-muted-foreground uppercase tracking-wider">
                <Globe className="size-3.5" />
                {t('sections.baseUrls')}
            </h4>
            <div className="rounded-2xl bg-surface-region overflow-hidden" data-slot="region">
                {baseUrls?.map((url, i) => (
                    <div key={i} className="flex items-center justify-between p-3 sm:p-4 hover:bg-accent/5 transition-colors">
                        <div className="flex flex-col gap-1 min-w-0">
                            <MonoSafeText value={url.url} className="text-sm select-all" />
                        </div>
                        <Badge
                            variant="secondary"
                            className={cn(
                                "h-5 px-1.5 text-xs",
                                url.delay < 300
                                    ? "bg-green-500/15 text-green-700 dark:text-green-400"
                                    : url.delay < 1000
                                        ? "bg-orange-500/15 text-orange-700 dark:text-orange-400"
                                        : "bg-red-500/15 text-red-700 dark:text-red-400"
                            )}
                        >
                            {url.delay}ms
                        </Badge>
                    </div>
                ))}
                {(!baseUrls || baseUrls.length === 0) && (
                    <div className="p-4 text-sm text-muted-foreground text-center">{t('noBaseUrls')}</div>
                )}
            </div>
        </section>
    );
}
