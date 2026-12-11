import "./globals.css";
import { ThemeProvider } from "@/provider/theme";
import { Toaster } from "@/components/ui/sonner"
import { LocaleProvider } from "@/provider/locale";
import QueryProvider from "@/provider/query";
import { ServiceWorkerRegister } from "@/components/sw-register";
import { TooltipProvider } from "@/components/animate-ui/components/animate/tooltip";

// 启动守卫：纯内联原生 JS（25 行），放在 <head> 里，早于 body 里的异步 chunk 脚本注册捕获监听。
// 触发条件二选一：捕获到同源 /_next/static/ 的 script/link 加载失败，或 12s 还没挂载完成；
// 触发后撤掉 #initial-loader、露出 #boot-fallback（原生手动刷新按钮），不自动刷新、不重试。
// 安装时与定时器触发时都看 window.__MOXIA_BOOTED__；app.tsx 挂载后置位并 dispatch 'moxia:booted' 立即拆除。
// body 未解析完（面板/loader 还取不到）时，show() 改为等 DOMContentLoaded，挂载成功后该监听也会被拆。
// 'moxia:booted' 与 web/src/lib/client-recovery.ts 的 BOOT_EVENT_NAME 必须一致（内联脚本无法 import）。
const BOOT_GUARD_SCRIPT = `(function () {
  if (window.__MOXIA_BOOTED__) return;  // 已挂载：不必装守卫
  var settled = false;
  function show() {  // 静态资源早失败或 12s 未挂载：撤 loader，露出原生兜底面板
    if (settled) return;
    var panel = document.getElementById('boot-fallback'); if (!panel) { document.addEventListener('DOMContentLoaded', show); return; }
    settled = true; clearTimeout(timer);
    window.removeEventListener('error', fail, true); document.removeEventListener('DOMContentLoaded', show);
    var loader = document.getElementById('initial-loader'); if (loader && loader.parentNode) loader.parentNode.removeChild(loader);
    panel.removeAttribute('hidden');
    var button = panel.querySelector('button'); if (button) button.onclick = function () { location.reload(); };
  }
  function boot() {  // 挂载成功：立刻拆定时器/监听（含 DOMContentLoaded），并收回可能已露出的面板
    settled = true; clearTimeout(timer);
    window.removeEventListener('error', fail, true); window.removeEventListener('moxia:booted', boot); document.removeEventListener('DOMContentLoaded', show);
    var panel = document.getElementById('boot-fallback'); if (panel) panel.setAttribute('hidden', '');
  }
  function fail(event) {  // 只认同源 /_next/static/ 的 script/link 加载失败
    var el = event.target; if (!el || (el.tagName !== 'SCRIPT' && el.tagName !== 'LINK')) return;
    var url; try { url = new URL(el.src || el.href || '', location.href); } catch (e) { return; }
    if (url.origin === location.origin && url.pathname.indexOf('/_next/static/') === 0) show();
  }
  window.addEventListener('error', fail, true); window.addEventListener('moxia:booted', boot);
  var timer = setTimeout(function () { if (!window.__MOXIA_BOOTED__) show(); }, 12000);
})();`;

export default function RootLayout({
  children,
}: Readonly<{
  children: React.ReactNode;
}>) {
  return (
    <html suppressHydrationWarning>
      <head>
        <meta name="theme-color" content="#eae9e3" />
        <meta name="application-name" content="Moxia" />
        <meta name="apple-mobile-web-app-capable" content="yes" />
        <meta name="apple-mobile-web-app-status-bar-style" content="black" />
        <meta name="apple-mobile-web-app-title" content="Moxia" />
        <meta name="mobile-web-app-capable" content="yes" />
        <meta name="mobile-web-app-status-bar-style" content="black" />
        <meta name="mobile-web-app-title" content="Moxia" />
        <link rel="manifest" href="./manifest.json" />
        <link rel="icon" href="./favicon.ico" sizes="any" />
        <link rel="apple-touch-icon" href="./apple-icon.png" />
        <title>Moxia</title>
        <style
          dangerouslySetInnerHTML={{
            __html: `
              #initial-loader {
                position: fixed;
                inset: 0;
                z-index: 9999;
                display: flex;
                align-items: center;
                justify-content: center;
                background: var(--background);
                color: #181A18;
                transition: opacity 200ms ease;
              }
              .dark #initial-loader {
                color: #EAE9E3;
              }
              @media (prefers-color-scheme: dark) {
                :root:not(.light) #initial-loader {
                  color: #EAE9E3;
                }
              }
              #initial-loader.octo-hide {
                opacity: 0;
                pointer-events: none;
              }
              #initial-loader svg {
                width: 120px;
                height: 120px;
              }
              /* 启动守卫的兜底面板：平时靠 hidden 隐藏，只有内联脚本 reveal 才取消 hidden */
              #boot-fallback {
                position: fixed;
                inset: 0;
                z-index: 10000;
                display: none;
                flex-direction: column;
                align-items: center;
                justify-content: center;
                gap: 12px;
                padding: 24px;
                text-align: center;
                background: var(--background, #eae9e3);
                color: #181A18;
              }
              #boot-fallback:not([hidden]) {
                display: flex;
              }
              .dark #boot-fallback {
                color: #EAE9E3;
              }
              @media (prefers-color-scheme: dark) {
                :root:not(.light) #boot-fallback {
                  color: #EAE9E3;
                }
              }
              #initial-loader .moxia-seal-group {
                transform-origin: 50px 50px;
                animation: moxiaPulse 1.8s ease-in-out infinite;
              }

              @keyframes moxiaPulse {
                0%   { opacity: 0.35; transform: scale(0.95); }
                50%  { opacity: 1; transform: scale(1); }
                100% { opacity: 0.35; transform: scale(0.95); }
              }

              @media (prefers-reduced-motion: reduce) {
                #initial-loader .moxia-seal-group {
                  animation: none !important;
                  opacity: 1 !important;
                  transform: none !important;
                }
              }
            `,
          }}
        />
        <script dangerouslySetInnerHTML={{ __html: BOOT_GUARD_SCRIPT }} />
      </head>
      <body className="antialiased">
        <div id="initial-loader" role="status" aria-label="Loading">
          <svg viewBox="0 0 100 100" xmlns="http://www.w3.org/2000/svg">
            <defs>
              <mask id="moxia-loader-mask">
                <rect x="8" y="8" width="84" height="84" rx="16" fill="#FFFFFF" />
                <polygon points="21,80 21,20 30,20 50,40 70,20 79,20 79,62 70,62 70,32.7 50,52.7 30,32.7 30,80" fill="#000000" />
                <polygon points="38,80 38,50 44.5,43.5 51.5,48.5 47,53.7 47,80" fill="#000000" />
                <polygon points="53,94 53,59 62,50 62,94" fill="#000000" />
              </mask>
            </defs>
            <g className="moxia-seal-group">
              <rect x="8" y="8" width="84" height="84" rx="16" fill="currentColor" mask="url(#moxia-loader-mask)" />
              <rect x="70" y="70" width="9" height="10" fill="#C84B31" />
            </g>
          </svg>
        </div>
        <div id="boot-fallback" hidden role="alert" aria-live="polite">
          <p style={{ margin: 0, fontSize: 16, fontWeight: 600 }}>页面暂时无法加载</p>
          <p style={{ margin: 0, fontSize: 14, opacity: 0.75 }}>静态资源没有加载成功，请检查网络后手动刷新一次。</p>
          <button
            type="button"
            style={{ border: '1px solid currentColor', borderRadius: 12, padding: '6px 14px', background: 'transparent', color: 'inherit', font: 'inherit', cursor: 'pointer' }}
          >
            手动刷新
          </button>
        </div>
        <ServiceWorkerRegister />
        <ThemeProvider attribute="class" defaultTheme="system" enableSystem disableTransitionOnChange>
          <QueryProvider>
            <LocaleProvider>
              <TooltipProvider>
                {children}
                <Toaster />
              </TooltipProvider>
            </LocaleProvider>
          </QueryProvider>
        </ThemeProvider>
      </body>
    </html>
  );
}
