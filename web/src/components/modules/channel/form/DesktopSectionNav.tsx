import type { ReactNode } from 'react';
import { flushSync } from 'react-dom';
import { cn } from '@/lib/utils';
import { channelProtectionFields } from '../channel-utils';
import type { FormContext } from './types';

const sections = ['basic', 'limits', 'protect', 'advanced'] as const;
export type DesktopSection = (typeof sections)[number];

type SectionProps = { active: DesktopSection; idPrefix: string };
export function DesktopSectionPanel({ active, idPrefix, section, children }: SectionProps & { section: DesktopSection; children: ReactNode }) {
    return (
        <section id={`${idPrefix}-panel-${section}`} role="tabpanel" aria-labelledby={`${idPrefix}-tab-${section}`}
            data-channel-section={section} hidden={section !== active} className="min-w-0 space-y-6">
            {children}
        </section>
    );
}

// Native submission cannot focus an invalid input inside a hidden panel. Reveal the
// first invalid field synchronously before asking the browser to explain the error.
export function revealInvalidField(form: HTMLFormElement, select: (section: DesktopSection) => void) {
    const field = form.querySelector<HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement>('input:invalid, select:invalid, textarea:invalid');
    if (!field) return false;
    const section = sections.find((item) => item === field.closest('[data-channel-section]')?.getAttribute('data-channel-section'));
    if (section) flushSync(() => select(section));
    field.focus();
    field.reportValidity();
    return true;
}

export function DesktopSectionNav({ active, idPrefix, onChange, formData, t }: SectionProps & Pick<FormContext, 'formData' | 't'> & {
    onChange: (section: DesktopSection) => void;
}) {
    const limits = [
        formData.max_concurrent > 0 && t('gateMaxPhrase', { n: formData.max_concurrent }),
        formData.rpm_limit > 0 && `RPM ${formData.rpm_limit}`,
        formData.tpm_limit > 0 && `TPM ${formData.tpm_limit}`,
    ].filter(Boolean).join(' · ');
    const fastOverride = (formData.cloak_fast_mode ?? '').trim().toLowerCase();
    const advanced = [
        formData.proxy || formData.channel_proxy.trim(),
        formData.cloak_profile_id || formData.cloak_shape.trim() || formData.cloak_mode !== 'auto' ||
            (formData.type === 1 && (fastOverride === 'on' || fastOverride === 'off')),
        formData.match_regex.trim(), formData.param_override.trim(), formData.custom_header?.some((h) => h.header_key.trim()),
        [formData.openai_chat_path, formData.openai_models_path, formData.openai_embeddings_path, formData.openai_images_path].some((path) => path?.trim()),
    ].filter(Boolean).length;
    const badges = {
        basic: '', limits: limits || t('gateUnlimited'), protect: t('protection.' + channelProtectionFields(formData).circuit_mode),
        advanced: advanced ? t('desktopSections.configured', { count: advanced }) : '',
    };
    return (
        <div role="tablist" aria-label={t('desktopSections.label')} className="inline-flex max-w-full flex-wrap gap-1 rounded-2xl bg-muted p-1">
            {sections.map((section, index) => (
                <button type="button" key={section} role="tab" tabIndex={active === section ? 0 : -1}
                    id={`${idPrefix}-tab-${section}`} aria-selected={active === section} aria-controls={`${idPrefix}-panel-${section}`}
                    onClick={() => onChange(section)}
                    onKeyDown={(event) => {
                        let target: number;
                        switch (event.key) {
                            case 'ArrowRight': target = (index + 1) % sections.length; break;
                            case 'ArrowLeft': target = (index + sections.length - 1) % sections.length; break;
                            case 'Home': target = 0; break;
                            case 'End': target = sections.length - 1; break;
                            default: return;
                        }
                        event.preventDefault();
                        onChange(sections[target]);
                        event.currentTarget.parentElement?.querySelectorAll<HTMLButtonElement>('[role="tab"]')[target]?.focus();
                    }}
                    className={cn('inline-flex min-h-9 items-center gap-2 rounded-xl px-4 py-2 text-sm',
                        active === section ? 'bg-card font-medium text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground')}>
                    {t(`desktopSections.${section}`)}
                    {badges[section] && <span className="rounded-md bg-primary/10 px-2 text-xs font-normal text-primary">{badges[section]}</span>}
                </button>
            ))}
        </div>
    );
}
