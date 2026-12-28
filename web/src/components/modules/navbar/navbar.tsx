"use client"

import { Fragment, useEffect, useRef, useState } from "react"
import { motion } from "motion/react"
import { Menu } from "lucide-react"
import { cn } from "@/lib/utils"
import { useNavStore, type NavItem } from "./nav-store"
import {
    MOBILE_DOCK_SLOTS,
    mobilePrimaryIdsForRole,
    navGroupsForRole,
    routesForRole,
    type RouteConfig,
} from "@/route/config"
import { usePreload } from "@/route/use-preload"
import { ENTRANCE_VARIANTS } from "@/lib/animations/fluid-transitions"
import { useAuthStore } from "@/api/endpoints/user"
import { useTranslations } from "next-intl"
import { NavMoreDrawer } from "./nav-more-drawer"

interface NavBarProps {
    activeItem?: NavItem;
    setActiveItem?: (item: NavItem) => void;
}

export function NavBar({ activeItem: controlledActiveItem, setActiveItem: controlledSetActiveItem }: NavBarProps = {}) {
    const { activeItem: storeActiveItem, setActiveItem: storeSetActiveItem } = useNavStore()
    const activeItem = controlledActiveItem ?? storeActiveItem
    const setActiveItem = controlledSetActiveItem ?? storeSetActiveItem
    const { preload } = usePreload()
    const role = useAuthStore((state) => state.user?.role)
    const routes = routesForRole(role)
    const groups = navGroupsForRole(role)
    const primaryIds = mobilePrimaryIdsForRole(role)
    const t = useTranslations('navbar')
    const navRef = useRef<HTMLElement>(null)
    const [moreOpen, setMoreOpen] = useState(false)

    // 桌面侧栏在矮窗口下（md:max-h-[calc(100dvh-2rem)] + md:overflow-y-auto）会纵向滚动：
    // 溢出说明当前项可能被挤出可视区，切页后把它滚进来（block/inline 都用 nearest，
    // 只在真被挡住时挪一点）。手机底栏是固定的 5 格 grid、不再横向滚动，所以这里只管桌面侧栏。
    useEffect(() => {
        const nav = navRef.current
        if (!nav) return
        const overflowsY = nav.scrollHeight > nav.clientHeight
        if (!overflowsY) return
        const active = nav.querySelector<HTMLElement>('[aria-current="page"]')
        active?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
    }, [activeItem])
    const handleRouteSelect = (item: NavItem) => {
        void preload(item).catch(() => undefined).finally(() => setActiveItem(item))
    }

    // 管理员桌面侧栏按组渲染：先给组名行，再渲染组内路由；非管理员保持原有扁平列表。
    // 组内顺序 = config 组内顺序，从 routesForRole 结果按 id 对齐取，查不到的 id 直接跳过。
    const sections: { labelKey: string | null; routes: typeof routes }[] = groups
        ? groups.map((group) => ({
              labelKey: group.labelKey,
              routes: group.routeIds.flatMap((id) => {
                  const route = routes.find((item) => item.id === id)
                  return route ? [route] : []
              }),
          }))
        : [{ labelKey: null, routes }]

    // 手机底栏的槽位：primaryIds 按顺序取路由（管理员 4 条 + 「更多」，普通用户 5 条正好排满）。
    const mobileRoutes = primaryIds.flatMap((id) => {
        const route = routes.find((item) => item.id === id)
        return route ? [route] : []
    }) as RouteConfig[]
    const showMobileMore = mobileRoutes.length < MOBILE_DOCK_SLOTS
    // 「更多」在停留于前 4 条以外的路由时才高亮，否则底栏会出现两个高亮。
    const moreActive = showMobileMore && !mobileRoutes.some((route) => route.id === activeItem)

    return (
        <>
            {/* 桌面 / 平板侧栏：分组、粘性、窄窗口内可纵向滚动。手机完全隐藏，改由下面固定的底栏承担。 */}
            <div className="relative z-50 hidden md:block md:min-h-screen">
                <motion.nav
                    ref={navRef}
                    aria-label="Main Navigation"
                    className={cn(
                        "md:sticky md:top-4 md:flex md:max-h-[calc(100dvh-2rem)] md:flex-col md:items-stretch md:gap-2 md:overflow-y-auto md:p-3",
                        "bg-sidebar/95 text-sidebar-foreground border border-sidebar-border rounded-3xl backdrop-blur-xl supports-[backdrop-filter]:bg-sidebar/80",
                        "shadow-sm"
                    )}
                    variants={ENTRANCE_VARIANTS.navbar}
                    initial="initial"
                    animate="animate"
                >
                    {sections.map((section, sectionIndex) => (
                        <Fragment key={section.labelKey ?? `flat-${sectionIndex}`}>
                            {section.labelKey && (
                                <div className="px-3 pt-2 pb-1 text-[10px] text-muted-foreground/60">
                                    {t(section.labelKey)}
                                </div>
                            )}
                            {section.routes.map((route, index) => {
                                const flatIndex =
                                    sections.slice(0, sectionIndex).reduce((sum, s) => sum + s.routes.length, 0) + index
                                const isActive = activeItem === route.id
                                const label = t(route.id)
                                return (
                                    <motion.button
                                        key={route.id}
                                        type="button"
                                        data-route-id={route.id}
                                        onClick={() => handleRouteSelect(route.id as NavItem)}
                                        onMouseEnter={() => { void preload(route.id).catch(() => undefined) }}
                                        aria-label={label}
                                        aria-current={isActive ? 'page' : undefined}
                                        title={label}
                                        className={cn(
                                            "relative flex h-10 w-36 shrink-0 items-center justify-start gap-2 overflow-hidden rounded-2xl px-3 text-left",
                                            isActive ? "text-sidebar-primary-foreground" : "text-sidebar-foreground/60 hover:bg-sidebar-accent"
                                        )}
                                        initial={{ opacity: 0, scale: 0.8 }}
                                        animate={{
                                            opacity: 1,
                                            scale: 1,
                                            transition: {
                                                delay: flatIndex * 0.05,
                                                duration: 0.3,
                                            }
                                        }}
                                        whileHover={{ scale: 1.03 }}
                                        whileTap={{ scale: 0.97 }}
                                    >
                                        {/* 指示块排在图标/文字之前，靠 DOM 顺序垫在下面，不再用 z-* 堆栈。 */}
                                        {isActive && (
                                            <motion.div
                                                layoutId="navbar-indicator"
                                                className="absolute inset-0 bg-sidebar-primary rounded-2xl"
                                                transition={{ type: "spring", stiffness: 300, damping: 30 }}
                                            />
                                        )}
                                        <span className="relative">
                                            <route.icon strokeWidth={2} />
                                        </span>
                                        <span className="relative min-w-0 whitespace-nowrap text-sm font-medium">
                                            {label}
                                        </span>
                                    </motion.button>
                                )
                            })}
                        </Fragment>
                    ))}
                </motion.nav>
            </div>

            {/* 手机底栏：贴底、跨满宽、5 等分 grid，每格 icon + 短标题，高度正好 h-14 = --mobile-nav-height 的内容段。
                安全区由底栏自己的 pb-[env(safe-area-inset-bottom,0px)] 撑开，滚动容器的余量见 --mobile-nav-height。 */}
            <nav
                data-mobile-dock
                aria-label="Mobile Navigation"
                className="fixed inset-x-0 bottom-0 z-[var(--z-dock)] grid grid-cols-5 gap-0 border-t border-border bg-background pb-[env(safe-area-inset-bottom,0px)] md:hidden"
            >
                {mobileRoutes.map((route) => {
                    const isActive = activeItem === route.id
                    return (
                        <button
                            key={route.id}
                            type="button"
                            data-route-id={route.id}
                            aria-label={t(route.id)}
                            aria-current={isActive ? 'page' : undefined}
                            onClick={() => handleRouteSelect(route.id as NavItem)}
                            className={cn(
                                'flex h-14 min-w-0 flex-col items-center justify-center gap-1 px-1 text-[11px] font-medium leading-none transition-colors',
                                isActive ? 'text-primary' : 'text-muted-foreground'
                            )}
                        >
                            <span
                                className={cn(
                                    'flex size-8 shrink-0 items-center justify-center rounded-lg transition-colors',
                                    isActive && 'bg-primary/10'
                                )}
                            >
                                <route.icon className="size-5 shrink-0" strokeWidth={2} />
                            </span>
                            <span className="w-full min-w-0 truncate text-center">{t(`short.${route.id}`)}</span>
                        </button>
                    )
                })}
                {showMobileMore && (
                    <button
                        type="button"
                        data-nav-more="true"
                        data-active={moreActive ? 'true' : undefined}
                        aria-label={t('more')}
                        aria-haspopup="dialog"
                        aria-expanded={moreOpen}
                        onClick={() => setMoreOpen(true)}
                        className={cn(
                            'flex h-14 min-w-0 flex-col items-center justify-center gap-1 px-1 text-[11px] font-medium leading-none transition-colors',
                            moreActive ? 'text-primary' : 'text-muted-foreground'
                        )}
                    >
                        <span
                            className={cn(
                                'flex size-8 shrink-0 items-center justify-center rounded-lg transition-colors',
                                moreActive && 'bg-primary/10'
                            )}
                        >
                            <Menu className="size-5 shrink-0" strokeWidth={2} />
                        </span>
                        <span className="w-full min-w-0 truncate text-center">{t('more')}</span>
                    </button>
                )}
            </nav>

            {showMobileMore && (
                <NavMoreDrawer
                    open={moreOpen}
                    onOpenChange={setMoreOpen}
                    routes={routes}
                    activeItem={activeItem}
                    onSelect={(item) => handleRouteSelect(item)}
                />
            )}
        </>
    )
}
