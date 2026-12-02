'use client';

import { Button } from '@/components/ui/button';
import type { RouteTargetsEditorState } from '../hooks/use-route-targets-editor';
import { accessPlanText } from '../text';

export function RouteJsonEditor({ editor }: { editor: RouteTargetsEditorState }) {
    const t = accessPlanText;
    const { advancedRef, applyJSON, fillJSON, jsonText, setJsonText } = editor;
    return (
        <details ref={advancedRef} className="shrink-0 rounded-2xl border border-border/70 bg-card/70">
            <summary className="flex cursor-pointer list-none items-center justify-between gap-3 px-3 py-2 text-sm font-medium text-foreground">
                <span className="min-w-0 truncate">{t('routes.batchTitle')}</span>
                <span className="min-w-0 truncate text-xs font-normal text-muted-foreground">{t('routes.batchHint')}</span>
            </summary>
            <div className="grid gap-3 border-t border-border/70 p-3">
                <div className="grid gap-2 rounded-2xl border border-border/70 bg-muted/15 p-3">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="text-sm font-medium text-card-foreground">{t('routes.jsonTitle')}</div>
                        <div className="flex min-w-0 flex-wrap gap-2">
                            <Button type="button" variant="outline" size="sm" className="rounded-xl" onClick={applyJSON} disabled={jsonText.trim().length === 0}>
                                <span className="min-w-0 truncate">{t('routes.jsonApply')}</span>
                            </Button>
                            <Button type="button" variant="outline" size="sm" className="rounded-xl" onClick={fillJSON}>
                                <span className="min-w-0 truncate">{t('routes.jsonCopy')}</span>
                            </Button>
                        </div>
                    </div>
                    <textarea
                        value={jsonText}
                        onChange={(event) => setJsonText(event.target.value)}
                        placeholder={t('routes.jsonPlaceholder')}
                        className="min-h-32 rounded-xl border border-input bg-background px-3 py-2 font-mono text-xs text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                    />
                </div>

                <div className="rounded-xl border border-border/70 bg-muted/15 px-3 py-2.5 text-xs leading-relaxed text-muted-foreground">
                    <div className="font-medium text-foreground">{t('routes.setupTitle')}</div>
                    <p className="mt-1 break-words">{t('routes.setupHint')}</p>
                    <p className="mt-1 break-words">{t('routes.groupRouteHint')}</p>
                </div>
            </div>
        </details>
    );
}
