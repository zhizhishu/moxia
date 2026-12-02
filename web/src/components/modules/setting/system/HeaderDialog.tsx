import { Check, Fingerprint, Loader2, X } from 'lucide-react';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import type { SystemContext } from './useSystemActions';
import type { HeaderProfileActions } from './HeaderProfile';

export function renderHeaderDialog(context: SystemContext, { handleSaveHeaderProfile }: HeaderProfileActions) {
    const { t, editingHeaderProfile, setEditingHeaderProfile, headerDraft, setHeaderDraft, setSetting } = context;
    return (
        <Dialog open={editingHeaderProfile !== null} onOpenChange={(open) => {
            if (!open) setEditingHeaderProfile(null);
        }}>
            <DialogContent className="max-h-[calc(100dvh-1rem)] w-[calc(100vw-1rem)] max-w-[calc(100vw-1rem)] overflow-hidden rounded-3xl border-border bg-card p-0 sm:max-w-3xl">
                <DialogHeader className="border-b border-border/60 px-5 py-4 text-left">
                    <DialogTitle className="flex items-center gap-2 text-lg">
                        <Fingerprint className="size-5" />
                        {editingHeaderProfile === 'claude' ? t('headerDefaults.claude') : t('headerDefaults.codex')}
                    </DialogTitle>
                    <DialogDescription className="text-sm">
                        {t('headerDefaults.hint')}
                    </DialogDescription>
                </DialogHeader>
                <div className="max-h-[min(70dvh,34rem)] overflow-y-auto px-5 py-4">
                    {editingHeaderProfile === 'claude' ? (
                        <div className="grid gap-3">
                            <div className="flex items-center justify-between gap-3 rounded-2xl border border-border bg-background/70 p-3">
                                <div className="min-w-0">
                                    <div className="text-sm font-medium">{t('headerDefaults.stabilizeDeviceProfile')}</div>
                                    <div className="text-xs text-muted-foreground">X-Stainless-OS / X-Stainless-Arch</div>
                                </div>
                                <Switch
                                    checked={headerDraft.claudeStabilizeDeviceProfile}
                                    onCheckedChange={(checked) => setHeaderDraft((draft) => ({ ...draft, claudeStabilizeDeviceProfile: checked }))}
                                />
                            </div>
                            {[
                                { label: 'Anthropic-Dangerous-Direct-Browser-Access', value: 'true', fixed: true },
                                { label: 'Anthropic-Version', value: '2023-06-01', fixed: true },
                                { label: 'User-Agent', value: headerDraft.claudeUserAgent, onChange: (value: string) => setHeaderDraft((draft) => ({ ...draft, claudeUserAgent: value })) },
                                { label: 'X-App', value: 'cli', fixed: true },
                                { label: 'X-Stainless-Lang', value: 'js', fixed: true },
                                { label: 'X-Stainless-OS', value: headerDraft.claudeOS, onChange: (value: string) => setHeaderDraft((draft) => ({ ...draft, claudeOS: value })) },
                                { label: 'X-Stainless-Arch', value: headerDraft.claudeArch, onChange: (value: string) => setHeaderDraft((draft) => ({ ...draft, claudeArch: value })) },
                                { label: 'X-Stainless-Package-Version', value: headerDraft.claudePackageVersion, onChange: (value: string) => setHeaderDraft((draft) => ({ ...draft, claudePackageVersion: value })) },
                                { label: 'X-Stainless-Retry-Count', value: '0', fixed: true },
                                { label: 'X-Stainless-Runtime', value: 'node', fixed: true },
                                { label: 'X-Stainless-Runtime-Version', value: headerDraft.claudeRuntimeVersion, onChange: (value: string) => setHeaderDraft((draft) => ({ ...draft, claudeRuntimeVersion: value })) },
                                { label: 'X-Stainless-Timeout', value: headerDraft.claudeTimeout, onChange: (value: string) => setHeaderDraft((draft) => ({ ...draft, claudeTimeout: value })) },
                            ].map((header) => (
                                <div key={header.label} className="grid min-w-0 gap-2 rounded-2xl border border-border bg-background/70 p-3 md:grid-cols-[minmax(12rem,0.8fr)_minmax(0,1.2fr)_auto] md:items-center">
                                    <span className="min-w-0 break-all font-mono text-xs text-muted-foreground">{header.label}</span>
                                    {header.fixed ? (
                                        <span className="min-w-0 break-all rounded-xl bg-muted/50 px-3 py-2 font-mono text-xs text-foreground">{header.value}</span>
                                    ) : (
                                        <Input
                                            value={header.value}
                                            onChange={(event) => header.onChange?.(event.target.value)}
                                            className="min-w-0 rounded-xl font-mono text-xs"
                                        />
                                    )}
                                    <span className="w-fit rounded-full bg-muted px-2 py-0.5 text-[11px] text-muted-foreground">
                                        {header.fixed ? t('headerDefaults.fixed') : t('headerDefaults.editable')}
                                    </span>
                                </div>
                            ))}
                        </div>
                    ) : (
                        <div className="grid gap-3">
                            {[
                                { label: 'Connection', value: 'Keep-Alive', fixed: true },
                                { label: 'Content-Type', value: 'application/json', fixed: true },
                                { label: 'Originator', value: 'codex_cli_rs', fixed: true },
                                { label: 'User-Agent', value: headerDraft.codexUserAgent, onChange: (value: string) => setHeaderDraft((draft) => ({ ...draft, codexUserAgent: value })) },
                                { label: 'X-Codex-Beta-Features', value: headerDraft.codexBetaFeatures, onChange: (value: string) => setHeaderDraft((draft) => ({ ...draft, codexBetaFeatures: value })) },
                            ].map((header) => (
                                <div key={header.label} className="grid min-w-0 gap-2 rounded-2xl border border-border bg-background/70 p-3 md:grid-cols-[minmax(12rem,0.8fr)_minmax(0,1.2fr)_auto] md:items-center">
                                    <span className="min-w-0 break-all font-mono text-xs text-muted-foreground">{header.label}</span>
                                    {header.fixed ? (
                                        <span className="min-w-0 break-all rounded-xl bg-muted/50 px-3 py-2 font-mono text-xs text-foreground">{header.value}</span>
                                    ) : (
                                        <Input
                                            value={header.value}
                                            onChange={(event) => header.onChange?.(event.target.value)}
                                            className="min-w-0 rounded-xl font-mono text-xs"
                                        />
                                    )}
                                    <span className="w-fit rounded-full bg-muted px-2 py-0.5 text-[11px] text-muted-foreground">
                                        {header.fixed ? t('headerDefaults.fixed') : t('headerDefaults.editable')}
                                    </span>
                                </div>
                            ))}
                        </div>
                    )}
                </div>
                <DialogFooter className="flex-col-reverse gap-2 border-t border-border/60 px-5 py-4 sm:flex-row">
                    <Button
                        type="button"
                        variant="outline"
                        onClick={() => setEditingHeaderProfile(null)}
                        className="w-full rounded-xl sm:w-auto"
                    >
                        <X className="size-4" />
                        {t('headerDefaults.cancel')}
                    </Button>
                    <Button
                        type="button"
                        onClick={handleSaveHeaderProfile}
                        disabled={setSetting.isPending}
                        className="w-full rounded-xl sm:w-auto"
                    >
                        {setSetting.isPending ? <Loader2 className="size-4 animate-spin" /> : <Check className="size-4" />}
                        {t('headerDefaults.save')}
                    </Button>
                </DialogFooter>
            </DialogContent>
        </Dialog>
    );
}
