import type { ReactNode } from 'react';
import { HelpCircle, type LucideIcon } from 'lucide-react';
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/animate-ui/components/animate/tooltip';

export function SettingText({ label, description, hint, strong = false }: { label: string; description: string; hint: string; strong?: boolean }) {
    return (
        <div className="min-w-0 space-y-1">
            <div className="flex flex-wrap items-center gap-2">
                <span className={`text-sm ${strong ? 'font-semibold' : 'font-medium'}`}>{label}</span>
                <TooltipProvider>
                    <Tooltip>
                        <TooltipTrigger asChild>
                            <HelpCircle className="size-4 text-muted-foreground cursor-help" />
                        </TooltipTrigger>
                        <TooltipContent className="max-w-xs whitespace-pre-line">
                            {hint}
                        </TooltipContent>
                    </Tooltip>
                </TooltipProvider>
            </div>
            <p className="text-xs leading-5 text-muted-foreground">{description}</p>
        </div>
    );
}

export function SystemCard({ icon: Icon, title, className = '', children }: {
    icon: LucideIcon;
    title: string;
    className?: string;
    children: ReactNode;
}) {
    return (
        <div className={`min-w-0 space-y-5 rounded-3xl border border-border bg-card p-4 sm:p-6 ${className}`}>
            <h2 className="flex min-w-0 items-center gap-2 text-lg font-bold text-card-foreground">
                <Icon className="h-5 w-5 shrink-0" />
                {title}
            </h2>
            {children}
        </div>
    );
}
