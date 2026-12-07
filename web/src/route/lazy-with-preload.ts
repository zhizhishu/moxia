import { lazy, ComponentType, LazyExoticComponent } from 'react';

// 预取失败只留一条定长通用告警：不打印原始错误（可能带 URL / 查询串），也绝不触发自动刷新。
const PRELOAD_FAILURE_WARNING = '[moxia] route chunk preload failed; it will be retried when the route renders';

type RouteModuleOf<T> = { default: T };

export function lazyWithPreload<T extends ComponentType<Record<string, never>>>(
    factory: () => Promise<RouteModuleOf<T>>
): LazyExoticComponent<T> & { preload: () => Promise<RouteModuleOf<T>> } {
    // 共享负载器：并发调用只发一次 import；失败后清空槽位，下一次渲染/预取重新尝试。
    let pending: Promise<RouteModuleOf<T>> | null = null;
    // 告警预算：每个懒组件最多一条，跨重试/多次 hover 都不再刷屏。
    let warned = false;

    const warnOnce = (): void => {
        if (warned) return;
        warned = true;
        console.warn(PRELOAD_FAILURE_WARNING);
    };

    const startLoad = (): Promise<RouteModuleOf<T>> => {
        try {
            return factory();
        } catch (error) {
            // factory 同步抛（极少数打包器形态）：按 rejection 处理，别让 preload 变成同步异常。
            return Promise.reject(error);
        }
    };

    const load = (): Promise<RouteModuleOf<T>> => {
        if (!pending) {
            pending = startLoad().catch((error: unknown) => {
                // 失败即清槽：否则一次网络抖动会把这条路由永久钉死在失败态。
                pending = null;
                throw error;
            });
        }
        return pending;
    };

    // 渲染路径走 load()：失败原样抛给外层 ErrorBoundary（不吞、不伪造组件）。
    const LazyComponent = lazy(load);

    const preload = (): Promise<RouteModuleOf<T>> => {
        const loading = load();
        // 观察者直接挂在共享 promise 上：并发 preload 共用同一次告警，且不改变它的 rejection。
        void loading.catch(warnOnce);
        return loading;
    };

    return Object.assign(LazyComponent, { preload });
}
