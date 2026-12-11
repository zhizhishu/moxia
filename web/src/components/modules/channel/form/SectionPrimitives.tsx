import { useState, type ReactNode } from 'react';
import { ChevronDown, HelpCircle } from 'lucide-react';
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/animate-ui/components/animate/tooltip';
import { Accordion, AccordionContent, AccordionItem, AccordionTrigger } from '@/components/ui/accordion';
import { cn } from '@/lib/utils';

/** Collapsing only hides fields; it never unmounts their state. */
export function MobileSection({ title, summary, children }: { title: string; summary?: string; children: ReactNode }) {
    const [open, setOpen] = useState(false);
    return (
        <section className="rounded-2xl bg-surface-region" data-slot="region">
            <button
                type="button"
                aria-expanded={open}
                onClick={() => setOpen((v) => !v)}
                className="flex min-h-12 w-full items-center justify-between gap-3 rounded-2xl px-4 py-3 text-left"
            >
                <span className="min-w-0">
                    <span className="block text-sm font-medium text-card-foreground">{title}</span>
                    {summary && <span className="mt-0.5 block truncate text-xs text-muted-foreground">{summary}</span>}
                </span>
                <ChevronDown className={cn('size-4 shrink-0 text-muted-foreground transition-transform', open && 'rotate-180')} />
            </button>
            <div hidden={!open}>
                <div className="grid min-w-0 grid-rows-[1fr] animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none">
                    <div className="min-h-0 min-w-0 space-y-4 overflow-hidden px-4 pb-4 pt-4">
                        {children}
                    </div>
                </div>
            </div>
        </section>
    );
}

export function HelpTip({ text, label }: { text: string; label: string }) {
    return (
        <TooltipProvider>
            <Tooltip>
                <TooltipTrigger asChild>
                    <button type="button" data-compact="true" aria-label={label} className="inline-flex size-6 min-h-0 min-w-0 shrink-0 items-center justify-center rounded-full align-middle text-muted-foreground hover:text-foreground">
                        <HelpCircle className="size-3.5" />
                    </button>
                </TooltipTrigger>
                <TooltipContent className="max-w-72">{text}</TooltipContent>
            </Tooltip>
        </TooltipProvider>
    );
}

export function AdvancedSettingsShell({ panel, title, children }: { panel: boolean; title: string; children: ReactNode }) {
    if (panel) {
        return (
            <div className="grid min-w-0 grid-rows-[1fr] animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none">
                <div className="min-h-0 min-w-0 overflow-hidden">
                    <section className="rounded-2xl bg-surface-region p-4" data-slot="region" aria-label={title}>
                        <div className="mb-4 text-sm font-medium text-card-foreground">{title}</div>
                        <div className="grid gap-4 lg:grid-cols-2 lg:items-start lg:gap-6">{children}</div>
                    </section>
                </div>
            </div>
        );
    }
    return (
        <div className="rounded-2xl bg-surface-region" data-slot="region">
            <Accordion type="single" collapsible className="w-full">
                <AccordionItem value="advanced" className="border-none">
                    <AccordionTrigger className="rounded-xl px-4 py-3 text-sm font-medium text-card-foreground transition-colors hover:bg-muted/30 hover:no-underline">
                        {title}
                    </AccordionTrigger>
                    <AccordionContent className="space-y-4 px-4 pb-4 pt-4">{children}</AccordionContent>
                </AccordionItem>
            </Accordion>
        </div>
    );
}
