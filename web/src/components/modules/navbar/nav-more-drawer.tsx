'use client';

import { useRef } from 'react';
import { useTranslations } from 'next-intl';
import { cn } from '@/lib/utils';
import {
    Dialog,
    DialogContent,
    DialogDescription,
    DialogHeader,
    DialogTitle,
} from '@/components/ui/dialog';
import { CommandSearchButton } from '@/components/modules/command/command-palette';
import { ADMIN_NAV_GROUPS, type RouteConfig } from '@/route/config';
import type { NavItem } from './nav-store';

/**
 * 手机底栏第 5 格「更多」打开的抽屉：管理员 16 条路由按 ADMIN_NAV_GROUPS 的 5 组全量列出，
 * 4 列网格、每格 min-h-16，标题允许两行完整显示（不 truncate）。
 * 顶部是唯一的命令入口：整行、带可见文字、复用 CommandSearchButton（手机上顶栏那颗是隐藏的）。
 * 抽屉的关闭 X 交给 @/components/ui/dialog 自带的默认关闭按钮，这里只保留底部「关闭」。
 * 底部留出 iPhone 全面屏安全区；点任意一项或「关闭」都会收起抽屉。
 */
export function NavMoreDrawer({
    open,
    onOpenChange,
    routes,
    activeItem,
    onSelect,
}: {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    routes: RouteConfig[];
    activeItem: NavItem;
    onSelect: (item: NavItem) => void;
}) {
    const t = useTranslations('navbar');
    // 一次性焦点交接标记：点命令入口时「抽屉关闭 → 全局搜索打开」会在同一个 click 里发生，
    // 抽屉如果在 close 阶段把焦点抢回去，palette 的输入框就收不到焦点。
    const handoffRef = useRef(false);

    const routeById = new Map(routes.map((route) => [route.id, route] as const));
    const close = () => onOpenChange(false);

    const handleOpenChange = (next: boolean) => {
        if (next) handoffRef.current = false;
        onOpenChange(next);
    };

    return (
        <Dialog open={open} onOpenChange={handleOpenChange}>
            <DialogContent
                onCloseAutoFocus={(event) => {
                    if (!handoffRef.current) return;
                    handoffRef.current = false;
                    event.preventDefault();
                }}
                className={cn(
                    'flex h-[calc(100dvh-2rem)] max-h-[min(45rem,calc(100dvh-2rem))] w-[calc(100vw-2rem)] max-w-md flex-col gap-3 overflow-hidden rounded-3xl sm:max-w-md',
                    'border-border bg-card p-4 text-card-foreground',
                    // 全面屏手机底部安全区：抽屉贴底时最后一行不会被 Home 指示条压住。
                    'pb-[max(1rem,env(safe-area-inset-bottom,0px))] [&_[data-slot=dialog-close]]:right-2 [&_[data-slot=dialog-close]]:top-2'
                )}
            >
                <DialogHeader className="min-w-0 shrink-0 text-left">
                    <DialogTitle className="text-base font-semibold">{t('more')}</DialogTitle>
                    <DialogDescription className="sr-only">{t('more')}</DialogDescription>
                </DialogHeader>

                {/* 唯一命令入口：整行、带可见文字，点击先标记交接并收起抽屉，palette 随即打开。 */}
                <CommandSearchButton
                    label={t('commandSearch')}
                    onOpen={() => {
                        handoffRef.current = true;
                        close();
                    }}
                    className="h-11 w-full shrink-0 justify-start gap-2 rounded-xl border border-border bg-muted/20 px-3 text-foreground hover:bg-muted"
                />

                <div className="min-h-0 min-w-0 flex-auto space-y-3 overflow-y-auto overscroll-y-contain pb-1 [@media(max-height:44rem)]:space-y-2">
                    {ADMIN_NAV_GROUPS.map((group) => (
                        <section key={group.labelKey} className="min-w-0 space-y-2">
                            <p className="min-w-0 truncate text-xs font-medium text-muted-foreground">
                                {t(group.labelKey)}
                            </p>
                            <div className="grid grid-cols-4 gap-2">
                                {group.routeIds.map((routeId) => {
                                    const route = routeById.get(routeId);
                                    if (!route) return null;
                                    const Icon = route.icon;
                                    const isActive = activeItem === routeId;
                                    const label = t(route.id);
                                    return (
                                        <button
                                            key={route.id}
                                            type="button"
                                            data-route-id={route.id}
                                            aria-current={isActive ? 'page' : undefined}
                                            aria-label={label}
                                            title={label}
                                            onClick={() => {
                                                onSelect(route.id as NavItem);
                                                close();
                                            }}
                                            className={cn(
                                                'flex min-h-16 min-w-0 flex-col items-center justify-center gap-1 rounded-xl border px-1 py-2 text-center [@media(max-height:44rem)]:min-h-12 [@media(max-height:44rem)]:py-1 transition-colors',
                                                isActive
                                                    ? 'border-primary/40 bg-primary/10 text-foreground'
                                                    : 'border-border bg-muted/20 text-foreground hover:bg-muted/40'
                                            )}
                                        >
                                            <Icon
                                                className={cn('size-4 shrink-0', isActive ? 'text-primary' : 'text-muted-foreground')}
                                                strokeWidth={2}
                                            />
                                            {/* 两行完整标签：不 truncate，长名（Access Plan / Risk Audit）换行显示全称。 */}
                                            <span className="w-full min-w-0 whitespace-normal break-words text-xs font-medium leading-tight">
                                                {label}
                                            </span>
                                        </button>
                                    );
                                })}
                            </div>
                        </section>
                    ))}
                </div>

                <button
                    type="button"
                    onClick={close}
                    className="inline-flex min-h-11 w-full shrink-0 items-center justify-center rounded-xl border border-border text-sm font-medium text-foreground transition-colors hover:bg-muted"
                >
                    {t('close')}
                </button>
            </DialogContent>
        </Dialog>
    );
}
