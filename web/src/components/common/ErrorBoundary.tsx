'use client';

import { Component, type ReactNode } from 'react';
import { attemptChunkAutoReload, buildSafeDiagnosticText, isChunkLoadError } from '@/lib/client-recovery';
import { clearOwnedAppCaches } from '@/lib/sw';

interface ErrorBoundaryProps {
    children: ReactNode;
    /** 菜单切换时清掉错误态：换了一条路由就该给新路由一次机会。 */
    resetKey?: string;
    /** 只用于诊断展示（在 client-recovery 里按白名单收窄）。 */
    routeId?: string;
}

interface ErrorBoundaryState {
    hasError: boolean;
    error: unknown;
    /** true = 已把恢复交给自动刷新，正在等页面重载。 */
    recovering: boolean;
    /** true = 这次是资源/chunk 类错误：重试未必生效（React.lazy 会缓存首次拒绝），刷新才能重新拉资源。 */
    chunkFailure: boolean;
    /** 一键刷新清缓存的进行态。 */
    clearing: boolean;
    copyFailed: boolean;
}

const COPY_FAILED_HINT = '自动复制不可用，请手动选中上面的文本复制';
const CLEARED_STATE: Omit<ErrorBoundaryState, 'hasError' | 'error'> = { recovering: false, chunkFailure: false, clearing: false, copyFailed: false };

// 纯 React 的错误边界：不依赖任何 provider / i18n，最坏情况下（资源没加载到）也能独立渲染。
export class ErrorBoundary extends Component<ErrorBoundaryProps, ErrorBoundaryState> {
    state: ErrorBoundaryState = { hasError: false, error: null, ...CLEARED_STATE };

    static getDerivedStateFromError(error: unknown): Partial<ErrorBoundaryState> {
        return { hasError: true, error, ...CLEARED_STATE };
    }

    componentDidCatch(error: unknown): void {
        // 普通渲染错误只显示兜底面板；chunk 类错误才尝试自动刷新（在线/存储/预算都由底层把关）。
        const chunkFailure = isChunkLoadError(error);
        this.setState({
            chunkFailure,
            recovering: chunkFailure ? attemptChunkAutoReload(error, this.props.routeId) : false,
        });
    }

    componentDidUpdate(previous: ErrorBoundaryProps): void {
        if (previous.resetKey === this.props.resetKey) return;
        if (!this.state.hasError) return;
        this.setState({ hasError: false, error: null, ...CLEARED_STATE });
    }

    private handleRetry = (): void => {
        // React.lazy 会缓存首次渲染的 rejection：重置状态重挂不会重新拉 chunk，重试也没用。
        // 所以 chunk 类错误的「重试」= 用户主动手动刷新（不占自动恢复预算）；普通渲染错误只重置状态。
        if (isChunkLoadError(this.state.error)) {
            try {
                window.location.reload();
            } catch {
                // 刷新被拦下：留在面板上，用户可改用「一键刷新清缓存」。
            }
            return;
        }
        this.setState({ hasError: false, error: null, ...CLEARED_STATE });
    };

    private handleClearAndReload = (): void => {
        if (this.state.clearing) return;
        this.setState({ clearing: true });
        const reload = (): void => {
            try {
                window.location.reload();
            } catch {
                // 极端情况下 reload 抛错：留在面板上，用户可以再点一次。
                this.setState({ clearing: false });
            }
        };
        // 只清我们自己的应用/静态缓存（字体、其它应用、localStorage 里的认证都不动），
        // 清完由这次点击触发一次手动刷新。
        void clearOwnedAppCaches().then(reload, reload);
    };

    private handleCopy = (text: string): void => {
        void this.copyText(text);
    };

    private async copyText(text: string): Promise<void> {
        try {
            const clipboard = navigator.clipboard;
            if (!clipboard || typeof clipboard.writeText !== 'function') {
                this.setState({ copyFailed: true });
                return;
            }
            await clipboard.writeText(text);
            this.setState({ copyFailed: false });
        } catch {
            this.setState({ copyFailed: true });
        }
    }

    render(): ReactNode {
        const { hasError, error, recovering, chunkFailure, clearing, copyFailed } = this.state;
        if (!hasError) return this.props.children;
        const diagnostics = buildSafeDiagnosticText({ error, routeId: this.props.routeId });
        return (
            <div className="flex h-full min-h-64 flex-col items-center justify-center gap-3 px-4 py-8 text-center">
                <p className="text-base font-semibold text-foreground">页面暂时无法加载</p>
                <p className="max-w-md text-sm leading-relaxed text-muted-foreground">
                    {recovering
                        ? '检测到资源更新，正在自动刷新恢复…'
                        : chunkFailure
                            ? '这个页面的资源没有加载成功。重试仍无效时，请用「一键刷新清缓存」重新拉取。'
                            : '这个页面渲染出错了，可以重试一次。'}
                </p>
                <div className="flex flex-wrap items-center justify-center gap-2">
                    <button
                        type="button"
                        onClick={this.handleRetry}
                        className="rounded-xl border border-border bg-background px-3 py-1.5 text-sm font-medium text-foreground transition-colors hover:bg-muted"
                    >
                        重试
                    </button>
                    <button
                        type="button"
                        onClick={this.handleClearAndReload}
                        disabled={clearing}
                        className="rounded-xl border border-border bg-background px-3 py-1.5 text-sm font-medium text-foreground transition-colors hover:bg-muted disabled:opacity-60"
                    >
                        {clearing ? '清理中…' : '一键刷新清缓存'}
                    </button>
                </div>
                <details className="w-full max-w-md text-left">
                    <summary className="cursor-pointer text-xs text-muted-foreground">诊断信息</summary>
                    <pre className="mt-2 max-h-40 select-all overflow-auto whitespace-pre-wrap break-all rounded-lg bg-muted p-2 text-[11px] leading-relaxed text-muted-foreground">
                        {diagnostics}
                    </pre>
                    <button
                        type="button"
                        onClick={() => this.handleCopy(diagnostics)}
                        className="mt-2 text-xs text-muted-foreground underline"
                    >
                        复制
                    </button>
                    {copyFailed ? <p className="mt-1 text-[11px] text-muted-foreground">{COPY_FAILED_HINT}</p> : null}
                </details>
            </div>
        );
    }
}
