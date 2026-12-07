import { Fingerprint, Pencil, Zap } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { SettingKey } from '@/api/endpoints/setting';
import { SettingText, SystemCard } from './SectionPrimitives';
import { DEFAULT_EFFORT_VALUES } from './settings';
import type { SystemContext } from './useSystemActions';
import type { HeaderProfileActions } from './HeaderProfile';

export function renderFingerprintSections(context: SystemContext, headers: HeaderProfileActions) {
    const { t, className, relayClaudeCLIShapeKeys, handleRelayClaudeCLIShapeKeysChange,
        claudeCLIReasoningEffort, setClaudeCLIReasoningEffort, initialClaudeCLIReasoningEffort,
        codexFastMode, handleCodexFastModeChange,
        codexDefaultReasoningEffort, setCodexDefaultReasoningEffort, initialCodexDefaultReasoningEffort,
        handleSave } = context;
    const { claudeHeaderRows, codexHeaderRows, openHeaderEditor } = headers;
    const effortSelect = (
        value: string,
        onChange: (value: string) => void,
        label: string,
        optionPrefix: 'claudeCLIReasoningEffort' | 'codexDefaultReasoningEffort',
    ) => (
        <Select value={value} onValueChange={onChange}>
            <SelectTrigger aria-label={label} className="w-full min-w-0">
                <SelectValue />
            </SelectTrigger>
            <SelectContent>
                {DEFAULT_EFFORT_VALUES.map((level) => (
                    <SelectItem key={level} value={level}>{t(`${optionPrefix}.${level}`)}</SelectItem>
                ))}
            </SelectContent>
        </Select>
    );
    const headerRows = (rows: typeof claudeHeaderRows) => (
        <div className="grid gap-1.5">
            {rows.map((header) => (
                <div key={header.key} className="grid min-w-0 gap-1 rounded-xl border border-border/50 bg-background/45 px-2 py-2 text-xs sm:grid-cols-[minmax(7.5rem,0.8fr)_minmax(0,1.2fr)] sm:gap-2 sm:border-0 sm:bg-transparent sm:px-0 sm:py-0">
                    <span className="min-w-0 break-all font-mono text-muted-foreground sm:truncate">{header.label}</span>
                    <span className="min-w-0 break-all font-mono text-foreground sm:truncate">{header.value}</span>
                </div>
            ))}
        </div>
    );
    const claudeCard = (
        <SystemCard key="claude" icon={Zap} title={t('sections.claude')} className={className}>
            <div className="grid min-w-0 gap-3">
                <p className="text-xs leading-5 text-muted-foreground">{t('headerDefaults.claudeDescription')}</p>
                {headerRows(claudeHeaderRows.slice(0, 5))}
                <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    data-compact="true"
                    onClick={() => openHeaderEditor('claude')}
                    className="h-8 w-fit rounded-xl max-sm:min-h-0 max-sm:min-w-0"
                >
                    <Pencil className="size-3.5" />
                    {t('headerDefaults.edit')}
                </Button>
                <div className="grid gap-3 border-t border-border/60 pt-3">
                    <div className="flex items-start justify-between gap-3">
                        <SettingText
                            label={t('relayClaudeCLIShapeKeys.label')}
                            description={t('relayClaudeCLIShapeKeys.description')}
                            hint={t('relayClaudeCLIShapeKeys.hint')}
                        />
                        <Switch
                            checked={relayClaudeCLIShapeKeys}
                            onCheckedChange={handleRelayClaudeCLIShapeKeysChange}
                            aria-label={t('relayClaudeCLIShapeKeys.label')}
                            className="shrink-0"
                        />
                    </div>
                    <div className="grid gap-2 sm:grid-cols-[minmax(0,1fr)_10rem] sm:items-center">
                        <SettingText
                            label={t('claudeCLIReasoningEffort.label')}
                            description={t('claudeCLIReasoningEffort.description')}
                            hint={t('claudeCLIReasoningEffort.hint')}
                        />
                        {effortSelect(claudeCLIReasoningEffort, (value) => {
                            setClaudeCLIReasoningEffort(value);
                            handleSave(SettingKey.ClaudeCLIReasoningEffort, value, initialClaudeCLIReasoningEffort.current);
                        }, t('claudeCLIReasoningEffort.label'), 'claudeCLIReasoningEffort')}
                    </div>
                </div>
            </div>
        </SystemCard>
    );
    const codexCard = (
        <SystemCard key="codex" icon={Fingerprint} title={t('sections.codex')} className={className}>
            <div className="grid min-w-0 gap-3">
                <p className="text-xs leading-5 text-muted-foreground">{t('headerDefaults.codexDescription')}</p>
                {headerRows(codexHeaderRows)}
                <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    data-compact="true"
                    onClick={() => openHeaderEditor('codex')}
                    className="h-8 w-fit rounded-xl max-sm:min-h-0 max-sm:min-w-0"
                >
                    <Pencil className="size-3.5" />
                    {t('headerDefaults.edit')}
                </Button>
                <div className="grid gap-3 border-t border-border/60 pt-3">
                    <div className="flex items-start justify-between gap-3">
                        <SettingText
                            label={t('codexFastMode.label')}
                            description={t('codexFastMode.description')}
                            hint={t('codexFastMode.hint')}
                        />
                        <Switch
                            checked={codexFastMode}
                            onCheckedChange={handleCodexFastModeChange}
                            aria-label={t('codexFastMode.label')}
                            className="shrink-0"
                        />
                    </div>
                    <div className="grid gap-2 sm:grid-cols-[minmax(0,1fr)_10rem] sm:items-center">
                        <SettingText
                            label={t('codexDefaultReasoningEffort.label')}
                            description={t('codexDefaultReasoningEffort.description')}
                            hint={t('codexDefaultReasoningEffort.hint')}
                        />
                        {effortSelect(codexDefaultReasoningEffort, (value) => {
                            setCodexDefaultReasoningEffort(value);
                            handleSave(SettingKey.CodexDefaultReasoningEffort, value, initialCodexDefaultReasoningEffort.current);
                        }, t('codexDefaultReasoningEffort.ariaLabel'), 'codexDefaultReasoningEffort')}
                    </div>
                </div>
            </div>
        </SystemCard>
    );
    return { claudeCard, codexCard };
}
