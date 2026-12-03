import "./globals.css";
import { ThemeProvider } from "@/provider/theme";
import { Toaster } from "@/components/ui/sonner"
import { LocaleProvider } from "@/provider/locale";
import QueryProvider from "@/provider/query";
import { ServiceWorkerRegister } from "@/components/sw-register";
import { TooltipProvider } from "@/components/animate-ui/components/animate/tooltip";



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
                background: hsl(var(--background));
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
        <ServiceWorkerRegister />
        <ThemeProvider attribute="class" defaultTheme="system" enableSystem>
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
