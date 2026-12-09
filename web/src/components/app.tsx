
'use client';

import { Suspense, useState, useEffect, useRef } from 'react';
import { motion, AnimatePresence } from "motion/react"
import { useAuth } from '@/api/endpoints/user';
import { getViewerScope } from '@/api/endpoints/user/auth-store';
import { LoginForm } from '@/components/modules/login';
import { APIKeyDashboard } from '@/components/modules/apikey-dashboard';
import { ContentLoader } from '@/route/content-loader';
import { NavBar } from './modules/navbar/navbar';
import { useNavStore } from './modules/navbar/nav-store';
import { useTranslations } from 'next-intl'
import Logo, { LOGO_DRAW_END_MS } from '@/components/modules/logo';
import { Toolbar } from '@/components/modules/toolbar';
import { CommandPalette, CommandSearchButton } from '@/components/modules/command/command-palette';
import { ENTRANCE_VARIANTS } from '@/lib/animations/fluid-transitions';
import { useQueryClient } from '@tanstack/react-query';
import { CONTENT_MAP, routeIdsForRole } from '@/route';
import { apiClient } from '@/api/client';
import { logger } from '@/lib/logger';
import { Button } from '@/components/ui/button';
import { ErrorBoundary } from '@/components/common/ErrorBoundary';
import { BOOT_EVENT_NAME, installGlobalChunkRecovery } from '@/lib/client-recovery';

function timeout(ms: number) {
    return new Promise<void>((resolve) => setTimeout(resolve, ms));
}

export function AppContainer() {
    const { isAuthenticated, isAPIKeyAuth, isLoading: authLoading, user, isAdmin } = useAuth();
    const { activeItem, setActiveItem } = useNavStore();
    const t = useTranslations('navbar');
    const loginT = useTranslations('login.button');
    const queryClient = useQueryClient();
    const [showLogin, setShowLogin] = useState(false);

    // Logo 动画完成状态
    const [logoAnimationComplete, setLogoAnimationComplete] = useState(false);
    const [bootstrapComplete, setBootstrapComplete] = useState(false);
    // 记录「哪一轮」引导预取正在跑：角色纠正 activeItem 时旧一轮会被清理，
    // 用布尔闩会把新一轮卡死（永远不再跑、也不置完成），导致 Logo 永远转。
    const bootstrapRunRef = useRef<string | null>(null);

    // 首屏最早的 server-rendered loader：一旦客户端开始渲染，就淡出移除
    useEffect(() => {
        const el = document.getElementById('initial-loader');
        if (!el) return;

        el.classList.add('octo-hide');
        const timer = setTimeout(() => el.remove(), 220);
        return () => clearTimeout(timer);
    }, []);

    // 启动守卫握手：全局 chunk 恢复只装一次；挂载成功才置位，再发事件让 layout 内联守卫立刻拆定时器/监听。
    useEffect(() => {
        installGlobalChunkRecovery();
        window.__MOXIA_BOOTED__ = true;
        window.dispatchEvent(new Event(BOOT_EVENT_NAME));
    }, []);

    useEffect(() => {
        const timer = setTimeout(() => setLogoAnimationComplete(true), LOGO_DRAW_END_MS);
        return () => clearTimeout(timer);
    }, []);

    useEffect(() => {
        if (!isAuthenticated || isAPIKeyAuth) return;
        const allowed = routeIdsForRole(user?.role);
        if (!(allowed as readonly string[]).includes(activeItem)) {
            setActiveItem('home');
        }
    }, [activeItem, isAPIKeyAuth, isAuthenticated, setActiveItem, user?.role]);

    useEffect(() => {
        if (authLoading) return;
        if (!isAuthenticated) {
            bootstrapRunRef.current = null;
            setBootstrapComplete(true);
            return;
        }

        const allowed = routeIdsForRole(user?.role);
        const safeActiveItem = (allowed as readonly string[]).includes(activeItem) ? activeItem : 'home';
        // 身份 + 当前路由组成一次预取任务：角色纠正到 home 不会产生「清理后又被闩住」的死局。
        const runKey = isAPIKeyAuth ? 'apikey' : `${user?.role ?? 'guest'}:${safeActiveItem}`;
        if (bootstrapRunRef.current === runKey) return;
        bootstrapRunRef.current = runKey;
        // 预取键必须和 home/user 页面的 viewer-scoped queryKey 完全一致，否则白跑一次还会绕过隔离。
        const viewerScope = getViewerScope();

        (async () => {
            try {
                const prefetches: Array<Promise<unknown>> = [];

                // API Key 认证模式：预取 dashboard stats
                if (isAPIKeyAuth) {
                    prefetches.push(
                        queryClient.prefetchQuery({
                            queryKey: ['apikey', 'dashboard', 'stats', viewerScope],
                            queryFn: async () => apiClient.get('/api/v1/apikey/stats'),
                        })
                    );
                } else {
                    // 普通用户认证模式：预取对应页面数据（越权/未知路由已在上方纠正为 home）
                    const component = CONTENT_MAP[safeActiveItem];
                    if (component?.preload) {
                        prefetches.push(component.preload());
                    }

                    switch (safeActiveItem) {
                        case 'home': {
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['stats', 'total', viewerScope],
                                    queryFn: async () => apiClient.get('/api/v1/stats/total'),
                                })
                            );
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['stats', 'daily', viewerScope],
                                    queryFn: async () => apiClient.get('/api/v1/stats/daily'),
                                })
                            );
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['stats', 'hourly', viewerScope],
                                    queryFn: async () => apiClient.get('/api/v1/stats/hourly'),
                                })
                            );
                            if (isAdmin) {
                                prefetches.push(
                                    queryClient.prefetchQuery({
                                        queryKey: ['channels', 'list'],
                                        queryFn: async () => apiClient.get('/api/v1/channel/list'),
                                    })
                                );
                            }
                            break;
                        }
                        case 'live-routing': {
                            // 该路由只给管理员：只有管理员才预取路由快照与用户列表。
                            if (isAdmin) {
                                prefetches.push(
                                    queryClient.prefetchQuery({
                                        queryKey: ['/api/v1/routing/snapshot'],
                                        queryFn: async () => apiClient.get('/api/v1/routing/snapshot'),
                                    })
                                );
                                prefetches.push(
                                    queryClient.prefetchQuery({
                                        queryKey: ['users', 'list', viewerScope],
                                        queryFn: async () => apiClient.get('/api/v1/user/list'),
                                    })
                                );
                            }
                            break;
                        }
                        case 'user': {
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['users', 'list', viewerScope],
                                    queryFn: async () => apiClient.get('/api/v1/user/list'),
                                })
                            );
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['redeem', 'list'],
                                    queryFn: async () => apiClient.get('/api/v1/redeem/list'),
                                })
                            );
                            break;
                        }
                        case 'key': {
                            // Key 页只列「我的」：这里的 queryKey 与 URL 必须和 useAPIKeyList({ scope: 'mine' })
                            // 算出来的完全一致（['apikeys','list',{scope:'mine',userID:null},<sessionId>] / ?scope=mine），
                            // 否则预取白跑、还会多打一次全量。别人的 Key 在「用户」页里管。
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['apikeys', 'list', { scope: 'mine', userID: null }].concat(viewerScope ? [viewerScope] : []),
                                    queryFn: async () => apiClient.get('/api/v1/apikey/list?scope=mine'),
                                })
                            );
                            break;
                        }
                        case 'prompt': {
                            if (isAdmin) {
                                prefetches.push(
                                    queryClient.prefetchQuery({
                                        queryKey: ['settings', 'list'],
                                        queryFn: async () => apiClient.get('/api/v1/setting/list'),
                                    })
                                );
                                prefetches.push(
                                    queryClient.prefetchQuery({
                                        queryKey: ['channels', 'list'],
                                        queryFn: async () => apiClient.get('/api/v1/channel/list'),
                                    })
                                );
                                prefetches.push(
                                    queryClient.prefetchQuery({
                                        queryKey: ['access-plans', 'list'],
                                        queryFn: async () => apiClient.get('/api/v1/access-plan/list'),
                                    })
                                );
                            }
                            break;
                        }
                        case 'channel': {
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['channels', 'list'],
                                    queryFn: async () => apiClient.get('/api/v1/channel/list'),
                                })
                            );
                            break;
                        }
                        case 'access-plan': {
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['access-plans', 'list'],
                                    queryFn: async () => apiClient.get('/api/v1/access-plan/list'),
                                })
                            );
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['channels', 'list'],
                                    queryFn: async () => apiClient.get('/api/v1/channel/list'),
                                })
                            );
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['models', 'list'],
                                    queryFn: async () => apiClient.get('/api/v1/model/list'),
                                })
                            );
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['models', 'channel'],
                                    queryFn: async () => apiClient.get('/api/v1/model/channel'),
                                })
                            );
                            break;
                        }
                        case 'model': {
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['models', 'list'],
                                    queryFn: async () => apiClient.get('/api/v1/model/list'),
                                })
                            );
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['models', 'last-update-time'],
                                    queryFn: async () => apiClient.get('/api/v1/model/last-update-time'),
                                })
                            );
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['settings', 'list'],
                                    queryFn: async () => apiClient.get('/api/v1/setting/list'),
                                })
                            );
                            break;
                        }
                        case 'risk-audit': {
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['settings', 'list'],
                                    queryFn: async () => apiClient.get('/api/v1/setting/list'),
                                })
                            );
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['channels', 'list'],
                                    queryFn: async () => apiClient.get('/api/v1/channel/list'),
                                })
                            );
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['apikeys', 'list'].concat(viewerScope ? [viewerScope] : []),
                                    queryFn: async () => apiClient.get('/api/v1/apikey/list'),
                                })
                            );
                            break;
                        }
                        case 'audit': {
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['channels', 'list'],
                                    queryFn: async () => apiClient.get('/api/v1/channel/list'),
                                })
                            );
                            break;
                        }
                        case 'migration': {
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['migration', 'newapi', 'jobs'],
                                    queryFn: async () => apiClient.get('/api/v1/migration/newapi/jobs'),
                                })
                            );
                            break;
                        }
                        case 'setting': {
                            prefetches.push(
                                queryClient.prefetchQuery({
                                    queryKey: ['settings', 'list'],
                                    queryFn: async () => apiClient.get('/api/v1/setting/list'),
                                })
                            );
                            break;
                        }
                        default:
                            break;
                    }
                }

                await Promise.race([
                    Promise.allSettled(prefetches),
                    timeout(5000),
                ]);
            } catch (e) {
                logger.warn('bootstrap prefetch failed:', e);
            } finally {
                // 完成标记是单调的：即使这一轮因路由纠正被清理，也不能把界面永久锁在 Logo。
                setBootstrapComplete(true);
            }
        })();

        return () => {
            // 只释放自己那轮，避免旧 effect 的清理把刚接手的新一轮锁掉。
            if (bootstrapRunRef.current === runKey) bootstrapRunRef.current = null;
        };
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [activeItem, authLoading, isAdmin, isAPIKeyAuth, isAuthenticated, setActiveItem, user?.role]);

    // 加载状态
    const isLoading =
        authLoading ||
        !logoAnimationComplete ||
        (isAuthenticated && !bootstrapComplete);

    // 加载页面
    if (isLoading) {
        return (
            <div className="min-h-screen flex items-center justify-center bg-background">
                <Logo size={120} animate />
            </div>
        );
    }

    // API Key 认证模式 - 显示 API Key Dashboard
    if (isAPIKeyAuth) {
        return (
            <AnimatePresence mode="wait">
                <APIKeyDashboard key="apikey-dashboard" />
            </AnimatePresence>
        );
    }

    if (!isAuthenticated && showLogin) {
        return (
            <AnimatePresence mode="wait">
                <LoginForm key="login" onLoginSuccess={() => setShowLogin(false)} />
            </AnimatePresence>
        );
    }

    const allowed = routeIdsForRole(user?.role);
    const activeRoute = isAuthenticated
        ? ((allowed as readonly string[]).includes(activeItem) ? activeItem : 'home')
        : 'home';
    const activeRouteTitle = t(activeRoute);

    // 主界面
    return (
        <motion.div
            key={isAuthenticated ? 'main-app' : 'public-home'}
            initial={{ opacity: 0 }}
            animate={{ opacity: 1 }}
            transition={{ duration: 0.3 }}
            className={`mx-auto flex h-dvh w-full max-w-6xl min-w-0 flex-col overflow-hidden px-3 sm:px-4 md:px-6 xl:max-w-7xl ${isAuthenticated ? 'md:grid md:grid-cols-[auto_1fr] md:gap-6' : ''}`}
        >
            {isAuthenticated && <NavBar activeItem={activeItem} setActiveItem={setActiveItem} />}
            {isAuthenticated && <CommandPalette />}
            <main className="flex min-h-0 w-full min-w-0 flex-1 flex-col">
                <header className="flex h-14 flex-none items-center gap-2 px-1 sm:px-2 md:my-6 md:h-auto">
                    {/* 手机上 logo 用原生 32px 实例，桌面另挂一个 48px 实例：两个尺寸都交给 Logo 自己的
                        size 决定，不再用外层容器缩放 / 裁切（不致于把 viewBox 裁坏）。两个实例都不传 animate，
                        不会额外触发绘制动画。 */}
                    <div className="shrink-0 md:hidden">
                        <Logo size={32} />
                    </div>
                    <div className="hidden shrink-0 md:block">
                        <Logo size={48} />
                    </div>
                    <div className="min-w-0 flex-1">
                        <motion.div
                            key={activeRoute}
                            variants={{
                                initial: { opacity: 0 },
                                animate: { opacity: 1 },
                            }}
                            initial="initial"
                            animate="animate"
                            transition={{ duration: 0.3 }}
                            className="flex min-w-0 items-center"
                        >
                            <span className="truncate text-xl font-bold md:mt-1 md:text-3xl">{activeRouteTitle}</span>
                        </motion.div>
                    </div>
                    <div className="ml-auto flex h-11 shrink-0 items-center gap-1">
                        {isAuthenticated ? (
                            <>
                                {/* 手机上不占顶栏：全局搜索入口收进底栏「更多」抽屉顶部。 */}
                                <div className="hidden md:flex">
                                    <CommandSearchButton />
                                </div>
                                <Toolbar />
                            </>
                        ) : (
                            <Button variant="outline" size="sm" className="rounded-xl" onClick={() => setShowLogin(true)}>
                                {loginT('submit')}
                            </Button>
                        )}
                    </div>
                </header>
                <motion.div
                    key={activeRoute}
                    variants={ENTRANCE_VARIANTS.content}
                    initial="initial"
                    animate="animate"
                    transition={{ duration: 0.25 }}
                    className="h-full min-h-0 flex-1"
                >
                    <ErrorBoundary resetKey={activeRoute} routeId={activeRoute}>
                        <Suspense fallback={<div className="flex h-full min-h-64 items-center justify-center text-sm text-muted-foreground">加载中...</div>}>
                            <ContentLoader activeRoute={activeRoute} />
                        </Suspense>
                    </ErrorBoundary>
                </motion.div>
            </main>
        </motion.div>
    );
}
