'use client';

import { useEffect, useState, type CSSProperties, type ReactNode } from 'react';
import { useTranslations } from 'next-intl';
import { Fingerprint, LifeBuoy, Monitor, ScrollText, User, UserPlus, type LucideIcon } from 'lucide-react';
import { PageWrapper } from '@/components/common/PageWrapper';
import { PillTabButton } from '@/components/common/PillTabButton';
import { SettingAppearance } from './Appearance';
import { SettingSystem } from './System';
import { SettingFingerprintProfile } from './FingerprintProfile';
import { SettingAccount } from './Account';
import { SettingAccessToken } from './AccessToken';
import { SettingInfo } from './Info';
import { SettingLLMSync } from './LLMSync';
import { SettingLog } from './Log';
import { SettingBackup } from './Backup';
import { SettingCircuitBreaker } from './CircuitBreaker';
import { SettingRequestLimit } from './RequestLimit';
import { SettingUserAccessAlert } from './UserAccessAlert';
import {
    DEFAULT_SETTING_TAB,
    SETTING_TAB_CARD_COUNTS,
    SETTING_TAB_IDS,
    clearSettingTabHash,
    parseSettingTabHash,
    writeSettingTabHash,
    type SettingTabId,
} from './tabs';

const TAB_ICONS: Record<SettingTabId, LucideIcon> = {
    general: User,
    relay: LifeBuoy,
    identity: Fingerprint,
    users: UserPlus,
    system: Monitor,
    logs: ScrollText,
};

// 主标签页内容一律 4/8/12 栅格：手机 4 列（子项 span-4 单列）/ md 8 列（span-4 两列）/ lg 12 列（span-6 两列），
// 子项统一 min-w-0，不再用 md:grid-cols-2 这种 2 列别名。
const TWO_COLUMNS = 'grid grid-cols-4 items-start gap-4 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-6';

// 每个标签一组「行」：行内两列，窄屏自动单列；需要横跨整行的卡片单独占一行。
// 卡片数要和 tabs.ts 的 SETTING_TAB_CARD_COUNTS 对得上（有单测核对）。
function renderTabRows(tab: SettingTabId): ReactNode[] {
    switch (tab) {
        case 'general':
            return [
                <div key="general" className={TWO_COLUMNS}>
                    <div className="grid min-w-0 gap-4">
                        <SettingInfo />
                        <SettingAccount />
                    </div>
                    <div className="grid min-w-0 gap-4">
                        <SettingAppearance />
                        <SettingAccessToken />
                    </div>
                </div>,
            ];
        case 'relay':
            return [
                <div key="breaker" className={TWO_COLUMNS}>
                    <SettingCircuitBreaker />
                    <SettingLog section="rescue" />
                </div>,
                <SettingSystem key="stream" section="stream" />,
                // 用户 × 方案 请求次数限制（next-1129b 第 2 件）：与熔断/流式同一层「准入/拒绝(429)」，
                // 放在转发与容错里最顺（示意 mock1-settings-card.html）。
                <SettingRequestLimit key="requestLimit" />,
                <SettingSystem key="upstreamError" section="upstreamError" />,
            ];
        case 'identity':
            return [
                <div key="headers" className={TWO_COLUMNS}>
                    <SettingSystem section="claude" />
                    <SettingSystem section="codex" />
                </div>,
                <SettingSystem key="cache" section="cache" />,
                <SettingSystem key="beta" section="claudeBetaStrip" />,
                <SettingFingerprintProfile key="profiles" />,
            ];
        case 'users':
            return [
                <div key="users" className={TWO_COLUMNS}>
                    <SettingSystem section="registration" />
                    <SettingSystem section="checkIn" />
                </div>,
                <SettingUserAccessAlert key="access" />,
            ];
        case 'system':
            return [
                <div key="system" className={TWO_COLUMNS}>
                    <SettingSystem section="network" />
                    <div className="grid min-w-0 gap-4">
                        <SettingLLMSync />
                        <SettingSystem section="stats" />
                    </div>
                </div>,
            ];
        case 'logs':
            return [
                <div key="logs" className={TWO_COLUMNS}>
                    <SettingLog section="log" />
                    <SettingBackup />
                </div>,
            ];
    }
}

function readInitialTab(): SettingTabId {
    if (typeof window === 'undefined') return DEFAULT_SETTING_TAB;
    return parseSettingTabHash(window.location.hash);
}

export function Setting() {
    const t = useTranslations('setting');
    const [tab, setTab] = useState<SettingTabId>(readInitialTab);

    // 地址栏 hash 是标签的「外部入口」：别人分享的 #relay 链接、手动改地址都能跳到对应标签。
    useEffect(() => {
        const onHashChange = () => setTab(parseSettingTabHash(window.location.hash));
        window.addEventListener('hashchange', onHashChange);
        return () => {
            window.removeEventListener('hashchange', onHashChange);
            clearSettingTabHash(window.location, window.history);
        };
    }, []);

    // 窄屏下标签栏横向滚动：当前标签（含从 #hash 直接打开的）要滚进可视区，不然看不出选中了哪个。
    useEffect(() => {
        if (typeof document === 'undefined') return;
        document.getElementById(`setting-tab-${tab}`)?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    }, [tab]);

    const selectTab = (next: SettingTabId) => {
        setTab(next);
        writeSettingTabHash(window.location, window.history, next);
    };

    return (
        <div className="flex h-full min-h-0 flex-col gap-3">
            <div className="shrink-0">
                {/* 手机 390：六个页签改两列换行排布，全部可见可点且每个都是 44px 热区；
                    md+ 仍是一行横向胶囊列，保留原来的滚动兜底。 */}
                <div className="overflow-x-auto scroll-px-2 pb-1 max-md:overflow-visible">
                    {/* md+ 是等分单行 + 滑动 pill（D3 seg-glide）；手机仍两列换行，pill 隐藏、按钮各自成块。
                        active 按钮自己那层 bg/border/阴影来自 globals.css 的不分层遗留桥（压过普通工具类），
                        所以这里用 important 变体把它在 md+ 抹平，让底下的 pill 成为唯一的高亮面。 */}
                    <div
                        role="tablist"
                        aria-label={t('tabs.ariaLabel')}
                        data-slot="seg-glide"
                        style={{ '--seg-n': SETTING_TAB_IDS.length, '--seg-i': Math.max(0, SETTING_TAB_IDS.indexOf(tab)) } as CSSProperties}
                        className="inline-grid w-max grid-flow-col auto-cols-fr items-center gap-1 rounded-lg border border-border bg-card px-2 py-1 shadow-xs md:min-w-0 md:gap-0 md:p-1 md:[&>button[aria-selected=true]]:border-transparent! md:[&>button[aria-selected=true]]:bg-transparent! md:[&>button[aria-selected=true]]:shadow-none! max-md:grid max-md:w-full max-md:grid-cols-2 max-md:grid-flow-row max-md:[&>button]:w-full max-md:[&>button]:max-w-none max-md:[&>button]:min-h-11"
                    >
                        <span aria-hidden="true" data-seg-pill="" className="max-md:hidden" />
                        {SETTING_TAB_IDS.map((id) => {
                            const Icon = TAB_ICONS[id];
                            return (
                                <PillTabButton
                                    key={id}
                                    role="tab"
                                    id={`setting-tab-${id}`}
                                    controls={`setting-panel-${id}`}
                                    icon={<Icon className="size-3.5 shrink-0" />}
                                    label={t(`tabs.${id}.label`)}
                                    count={SETTING_TAB_CARD_COUNTS[id]}
                                    active={tab === id}
                                    onClick={() => selectTab(id)}
                                />
                            );
                        })}
                    </div>
                </div>
                {/* 副标题不渲染（R2）；keys 保留，setting-tabs 的 keysIn/description 指纹要求本节仍存在该文字。 */}
                <p className="sr-only">{t(`tabs.${tab}.description`)}</p>
            </div>

            <div
                role="tabpanel"
                id={`setting-panel-${tab}`}
                aria-labelledby={`setting-tab-${tab}`}
                className="min-h-0 flex-1 overflow-y-auto overscroll-contain rounded-t-3xl pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4"
            >
                {/* 安全底距只放在真正滚动的这一层（外层 tabpanel）；子层不再重复叠加。 */}
                <PageWrapper key={tab} className="space-y-4 animate-[reveal-in_240ms_var(--motion-enter-ease)] motion-reduce:animate-none">
                    {renderTabRows(tab)}
                </PageWrapper>
            </div>
        </div>
    );
}
