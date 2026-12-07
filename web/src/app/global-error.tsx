'use client';

// 根布局自己崩掉时 Next 用这个文件替换整棵树：不能假设 globals.css / 主题 provider / i18n 还在，
// 所以这里只用内联样式与原生 DOM，错误信息也只展示白名单里的类型名。
const SAFE_ERROR_NAMES = ['Error', 'TypeError', 'RangeError', 'ChunkLoadError'];

function safeErrorName(error: unknown): string {
    try {
        if (error !== null && typeof error === 'object') {
            const name = (error as { name?: unknown }).name;
            if (typeof name === 'string' && SAFE_ERROR_NAMES.indexOf(name) !== -1) return name;
        }
    } catch {
        // 读 name 本身都可能抛：降级成通用名。
    }
    return 'Error';
}

export default function GlobalError({ error }: { error: Error & { digest?: string }; reset: () => void }) {
    const reload = (): void => {
        try {
            window.location.reload();
        } catch {
            // 刷新被拦下也只能停在这里，让用户自己再点一次。
        }
    };

    return (
        <html lang="zh-CN">
            <body
                style={{
                    margin: 0,
                    minHeight: '100vh',
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'center',
                    background: 'var(--background, #eae9e3)',
                    color: 'var(--foreground, #181a18)',
                    fontFamily: 'system-ui, -apple-system, "Segoe UI", sans-serif',
                }}
            >
                <main style={{ maxWidth: 420, padding: 24, textAlign: 'center' }}>
                    <h1 style={{ margin: '0 0 8px', fontSize: 18, fontWeight: 600 }}>页面暂时无法加载</h1>
                    <p style={{ margin: '0 0 16px', fontSize: 14, lineHeight: 1.6, opacity: 0.75 }}>
                        应用启动时出错了。可以手动刷新重试；如果一直失败，请稍后再来。
                    </p>
                    <button
                        type="button"
                        onClick={reload}
                        style={{
                            border: '1px solid currentColor',
                            borderRadius: 12,
                            padding: '6px 14px',
                            background: 'transparent',
                            color: 'inherit',
                            font: 'inherit',
                            cursor: 'pointer',
                        }}
                    >
                        手动刷新
                    </button>
                    <p style={{ marginTop: 16, marginBottom: 0, fontSize: 12, opacity: 0.6 }}>
                        错误类型：{safeErrorName(error)}
                    </p>
                </main>
            </body>
        </html>
    );
}
