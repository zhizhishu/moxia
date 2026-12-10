import type { ReactNode } from 'react';
import { HelpCircle, type LucideIcon } from 'lucide-react';
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/animate-ui/components/animate/tooltip';

export function SettingText({ label, description, hint, strong = false }: { label: string; description: string; hint: string; strong?: boolean }) {
    // 一概念一解释（R2）：描述不再单独成段；没有 hint 时描述本身充当该行唯一提示。
    const tip = hint || description;
    return (
        <div className="min-w-0 space-y-1">
            <div className="flex flex-wrap items-center gap-2">
                <span className={`text-sm ${strong ? 'font-semibold' : 'font-medium'}`}>{label}</span>
                {tip && (
                    <TooltipProvider>
                        <Tooltip>
                            <TooltipTrigger asChild>
                                <HelpCircle className="size-4 text-muted-foreground cursor-help" />
                            </TooltipTrigger>
                            <TooltipContent className="max-w-xs whitespace-pre-line">
                                {tip}
                            </TooltipContent>
                        </Tooltip>
                    </TooltipProvider>
                )}
            </div>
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
